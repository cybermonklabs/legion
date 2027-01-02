package hostedci

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/oidc"
)

// Verifier verifies a token's signature, issuer, audience and times, and reads its other claims
// into each of into: an *oidc.LazyVerifier for the hosted CI issuer, or a test's verifier over fixed
// keys.
type Verifier interface {
	VerifyClaims(ctx context.Context, raw string, into ...any) (oidc.Claims, error)
}

// Claims are the claims of a GitHub Actions OIDC token that admission reads. GitHub sends each as a
// string, ref_protected and run_attempt among them.
type Claims struct {
	Repository        string `json:"repository"`
	RepositoryOwnerID string `json:"repository_owner_id"`
	RepositoryID      string `json:"repository_id"`
	Ref               string `json:"ref"`
	RefProtected      string `json:"ref_protected"`
	RunnerEnvironment string `json:"runner_environment"`
	WorkflowRef       string `json:"workflow_ref"`
	JobWorkflowRef    string `json:"job_workflow_ref"`
	Environment       string `json:"environment"`
	EventName         string `json:"event_name"`
	RunID             string `json:"run_id"`
	RunAttempt        string `json:"run_attempt"`
}

// The rules a token must meet against one grant, in the order admission judges them. A refusal
// names the rule, never the token's value.
const (
	RuleConfigured        = "configured"
	RuleRepositoryOwnerID = "repository_owner_id"
	RuleRepositoryID      = "repository_id"
	RuleRef               = "ref"
	RuleRefProtected      = "ref_protected"
	RuleRunnerEnvironment = "runner_environment"
	RuleWorkflowRef       = "workflow_ref"
	RuleJobWorkflowRef    = "job_workflow_ref"
	RuleEnvironment       = "environment"
	RuleEventName         = "event_name"
	RuleRun               = "run_id"
	RuleOneGrant          = "one_grant"
)

var grantRules = []string{
	RuleRepositoryOwnerID, RuleRepositoryID, RuleRef, RuleRefProtected, RuleRunnerEnvironment,
	RuleWorkflowRef, RuleJobWorkflowRef, RuleEnvironment, RuleEventName,
}

// Caller is an admitted hosted job: the grant its token matched and the run it is. Repository is
// the token's repository in lower case, NamedRepository as the token names it. Its identity, which
// binds a census request to the job that registered it, is the grant's name, the repository id, the
// run id and the run attempt.
type Caller struct {
	Grant           Grant
	Repository      string
	NamedRepository string
	RepositoryID    string
	RunID           string
	RunAttempt      string
}

// Identity is the caller's identity as one string, for a log line.
func (c Caller) Identity() string {
	return c.Grant.Name + "/" + c.RepositoryID + "/" + c.RunID + "/" + c.RunAttempt
}

// ErrIssuerUnavailable is a token admission could not judge because the issuer's keys cannot be
// read: the caller tries again later.
var ErrIssuerUnavailable = errors.New("hostedci: the hosted CI token issuer cannot be reached")

// TokenRefusal is a token the verifier refused: a bad signature, another issuer or audience, or a
// time it is not valid at. Reason is oidc.Reason's word for it.
type TokenRefusal struct {
	Reason string
}

func (r *TokenRefusal) Error() string {
	return "hostedci: the hosted CI token is refused (" + r.Reason + ")"
}

// RuleRefusal is a verified token that matches no single grant. Rule is the first rule the closest
// grant refuses it by, RuleOneGrant where it matches more than one, or RuleConfigured where no
// grant is configured.
type RuleRefusal struct {
	Rule string
}

func (r *RuleRefusal) Error() string {
	switch r.Rule {
	case RuleConfigured:
		return "this deployment names no hosted CI grant (DISPATCH_HOSTED_CI_GRANTS)"
	case RuleOneGrant:
		return "the token matches more than one hosted CI grant"
	}
	return "the token matches no hosted CI grant: it fails the rule " + r.Rule
}

// Admission admits a hosted job's token under exactly one grant.
type Admission struct {
	verifier Verifier
	grants   []Grant
}

// NewAdmission is the admission of tokens verifier verifies under grants. A nil verifier or no
// grant admits no token (RuleConfigured).
func NewAdmission(verifier Verifier, grants []Grant) *Admission {
	return &Admission{verifier: verifier, grants: slices.Clone(grants)}
}

// Configured says whether a's verifier and grants can admit any token.
func (a *Admission) Configured() bool {
	return a != nil && a.verifier != nil && len(a.grants) > 0
}

// Grants are a's grants.
func (a *Admission) Grants() []Grant {
	if a == nil {
		return nil
	}
	return slices.Clone(a.grants)
}

// Admit verifies raw and matches its claims against the grants: *TokenRefusal for a token the
// verifier refuses, ErrIssuerUnavailable where the issuer cannot be read, *RuleRefusal for a
// verified token that matches no single grant, and else the caller.
func (a *Admission) Admit(ctx context.Context, raw string) (Caller, error) {
	if !a.Configured() {
		return Caller{}, &RuleRefusal{Rule: RuleConfigured}
	}
	var claims Claims
	if _, err := a.verifier.VerifyClaims(ctx, raw, &claims); err != nil {
		if errors.Is(err, oidc.ErrIssuerUnavailable) || errors.Is(err, oidc.ErrCancelled) {
			return Caller{}, fmt.Errorf("%w: %w", ErrIssuerUnavailable, err)
		}
		return Caller{}, &TokenRefusal{Reason: oidc.Reason(err)}
	}
	grant, err := Match(claims, a.grants)
	if err != nil {
		return Caller{}, err
	}
	if !digitsForm.MatchString(claims.RunID) || !digitsForm.MatchString(claims.RunAttempt) {
		return Caller{}, &RuleRefusal{Rule: RuleRun}
	}
	return Caller{
		Grant: grant, Repository: strings.ToLower(claims.Repository), NamedRepository: claims.Repository, RepositoryID: claims.RepositoryID,
		RunID: claims.RunID, RunAttempt: claims.RunAttempt,
	}, nil
}

// Match is the one grant claims meet every rule of, or a *RuleRefusal.
func Match(claims Claims, grants []Grant) (Grant, error) {
	if len(grants) == 0 {
		return Grant{}, &RuleRefusal{Rule: RuleConfigured}
	}
	var matched []Grant
	closest := -1
	for _, grant := range grants {
		failed := firstFailedRule(claims, grant)
		if failed < 0 {
			matched = append(matched, grant)
			continue
		}
		closest = max(closest, failed)
	}
	switch len(matched) {
	case 1:
		return matched[0], nil
	case 0:
		return Grant{}, &RuleRefusal{Rule: grantRules[closest]}
	}
	return Grant{}, &RuleRefusal{Rule: RuleOneGrant}
}

func firstFailedRule(claims Claims, grant Grant) int {
	for i, rule := range grantRules {
		if !meets(rule, claims, grant) {
			return i
		}
	}
	return -1
}

func meets(rule string, claims Claims, grant Grant) bool {
	switch rule {
	case RuleRepositoryOwnerID:
		return claims.RepositoryOwnerID != "" && claims.RepositoryOwnerID == grant.RepositoryOwnerID
	case RuleRepositoryID:
		return claims.RepositoryID != "" && claims.RepositoryID == grant.RepositoryID
	case RuleRef:
		return claims.Ref == grant.Ref
	case RuleRefProtected:
		return claims.RefProtected == "true"
	case RuleRunnerEnvironment:
		return claims.RunnerEnvironment == "github-hosted"
	case RuleWorkflowRef:
		return strings.HasSuffix(claims.WorkflowRef, "@"+grant.Ref)
	case RuleJobWorkflowRef:
		return claims.JobWorkflowRef == grant.JobWorkflowRef
	case RuleEnvironment:
		return claims.Environment == grant.Environment
	case RuleEventName:
		return slices.Contains(GrantedEvents, claims.EventName) && slices.Contains(grant.Events, claims.EventName)
	}
	return false
}
