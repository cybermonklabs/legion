package workloadsession

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/oidcissuer"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/serverwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Sessions signs workload sessions in from the service's own issuers and store, as a Verifier's
// ciphertoken.Sessions, and holds every session's answer, a broker token's included, to the
// store's row of its session.
type Sessions struct {
	config   Config
	verifier identity.InstanceVerifier
	store    *Store
	clock    clock.Clock
}

var _ ciphertoken.Sessions = (*Sessions)(nil)

// New is the sign-in of config's workload sessions against store. Each issuer's keys are read when
// a token first needs them, under arm.
func New(config Config, store *Store, arm oidc.WaitArm, clk clock.Clock) *Sessions {
	if clk == nil {
		clk = clock.Real()
	}
	return &Sessions{config: config, verifier: oidcissuer.NewInstanceVerifier(config.Issuers, arm, clk), store: store, clock: clk}
}

// Store is the store the sessions are held to.
func (s *Sessions) Store() *Store { return s.store }

func (s *Sessions) Config() Config { return s.config }

// Takes reports whether token names one of the listed issuers as its iss. It reads the token's
// text only, verifies nothing, and takes no broker token, which is opaque.
func (s *Sessions) Takes(token string) bool {
	if s == nil || len(s.config.Issuers) == 0 || !oidc.LooksLikeJWT(token) {
		return false
	}
	iss, err := oidc.UnverifiedIssuer(token)
	return err == nil && s.verifier.TakesIssuer(iss)
}

// Workload is what a verified workload token names.
type Workload struct {
	Account  Account
	Instance string
	Expiry   time.Time
}

// Verify verifies token against the listed issuers at the service's audience, and answers the
// account entry of its account and the workload its instance claim names. An issuer whose keys
// cannot be read is ciphertoken.ErrWorkloadIssuerDown; every other failure is
// ciphertoken.ErrWorkloadToken, or ciphertoken.ErrWorkloadAccount for an account no entry lists.
func (s *Sessions) Verify(ctx context.Context, token string) (Workload, error) {
	claims, err := s.verifier.VerifyAccount(ctx, token)
	if errors.Is(err, oidc.ErrIssuerUnavailable) {
		return Workload{}, fmt.Errorf("%w: %w", ciphertoken.ErrWorkloadIssuerDown, err)
	}
	if err != nil {
		return Workload{}, fmt.Errorf("%w: %w", ciphertoken.ErrWorkloadToken, err)
	}
	if claims.PodUID == "" {
		return Workload{}, fmt.Errorf("%w: %s presented a token whose instance claim names no workload", ciphertoken.ErrWorkloadToken, claims.Subject)
	}
	for _, issuer := range s.config.Issuers {
		name, named := strings.CutPrefix(claims.Subject, oidcissuer.AccountPrefix+issuer.Name+":")
		if issuer.Name != claims.Issuer || !named {
			continue
		}
		account, listed := s.config.Account(issuer.URL, name)
		if !listed {
			return Workload{}, fmt.Errorf("%w: %s", ciphertoken.ErrWorkloadAccount, claims.Subject)
		}
		return Workload{Account: account, Instance: claims.PodUID, Expiry: claims.Expiry}, nil
	}
	return Workload{}, fmt.Errorf("%w: %s", ciphertoken.ErrWorkloadAccount, claims.Subject)
}

// Introspect answers token's sign-in as session from the service's own record, in the checks'
// order: the token (Verify), its account's entry, the session it names, the session's assignment
// and its match with the token, and the assignment's force. A live answer binds the session to the
// key the assignment names, so the caller's proof is checked against that key, and names the
// assignment it was admitted under, which Admits holds each request to.
//
// A person's account answers a session of the person, as a person's pod's session is answered, with
// the authority a person's pod's token states; a project's account answers a session held to the one
// project, with no person and no service, whose authority names the project's principal and the
// project's Legion owner.
// The answer holds for at most oauthwire.MaxValidFor, and never past the token's expiry.
func (s *Sessions) Introspect(ctx context.Context, token, session string) (oauthwire.Introspection, error) {
	workload, err := s.Verify(ctx, token)
	if err != nil {
		return oauthwire.Introspection{}, err
	}
	if session == "" {
		return oauthwire.Introspection{}, ciphertoken.ErrWorkloadSession
	}
	assignment, found, err := s.store.Read(ctx, s.store.DB, session, false)
	if err != nil {
		return oauthwire.Introspection{}, fmt.Errorf("%w: %w", ciphertoken.ErrAssignmentsUnread, err)
	}
	if !found || assignment.Released {
		return oauthwire.Introspection{}, ciphertoken.ErrAssignmentMissing
	}
	account := workload.Account
	if assignment.Runtime != RuntimeActor || assignment.Issuer != account.Issuer.URL || assignment.Account != account.Name ||
		assignment.WorkloadUID != workload.Instance || assignment.Principal != account.Principal {
		return oauthwire.Introspection{}, ciphertoken.ErrAssignmentMismatch
	}
	if !assignment.InForce {
		return oauthwire.Introspection{}, fencing(assignment)
	}
	validFor := min(oauthwire.MaxValidFor, workload.Expiry.Sub(s.clock.Now())) / time.Second
	if validFor < 1 {
		return oauthwire.Introspection{}, fmt.Errorf("%w: the token expires within a second", ciphertoken.ErrWorkloadToken)
	}
	seconds := int64(validFor)
	answer := oauthwire.Introspection{
		Active:     true,
		ClientID:   oauthwire.ExchangeClientID,
		Session:    session,
		Thumbprint: assignment.Thumbprint,
		ExpiresAt:  workload.Expiry.Unix(),
		ValidFor:   &seconds,
		Workload:   &oauthwire.WorkloadAssignment{Principal: assignment.Principal, Record: assignment.Record()},
	}
	if person := account.Person(); person != "" {
		// PersonPod marks the session as a person's pod is marked, so that each service keeps the
		// person's own decisions from it as from the pod (a Dispatch credential's PersonPod).
		answer.Person, answer.ProjectScope, answer.PersonPod = person, oauthwire.ProjectScopePerson, true
		answer.Authority, _ = oauthwire.Authority(oauthwire.Claims{Person: person, ProjectScope: answer.ProjectScope, PersonPod: true}, nil)
	} else {
		answer.ProjectScope, answer.Projects = oauthwire.ProjectScopeNamed, []string{account.Project()}
		answer.Authority, _ = native.EncodeTokenAnswer(native.TokenAnswer{Scope: answer.ProjectScope, Projects: answer.Projects,
			Owner: "legion-" + legionclaim.ProjectToken(account.Project()), OnBehalfOf: account.Principal})
	}
	return answer, nil
}

// Admits holds answer to its session's row as the store holds it now (Store.Holds), and answers
// the record of the assignment it stands under.
func (s *Sessions) Admits(ctx context.Context, answer oauthwire.Introspection) (string, error) {
	return s.store.Holds(ctx, s.store.DB, ClaimOf(answer), false)
}

// Claim is what a signed-in session stands on of where it runs: for a workload session, the
// assignment it was admitted under (Record); for a session of a broker token, the pod, the person
// and the key the broker attests.
type Claim struct {
	Session string
	// Record is the assignment a workload session was admitted under, and "" for every session
	// of a broker token.
	Record     string
	PersonPod  bool
	SandboxUID string
	Person     string
	Thumbprint string
}

// ClaimOf is the claim of a live answer.
func ClaimOf(answer oauthwire.Introspection) Claim {
	claim := Claim{Session: answer.Session, PersonPod: answer.PersonPod, SandboxUID: answer.SandboxUID, Person: answer.Person, Thumbprint: answer.Thumbprint}
	if answer.Workload != nil {
		claim.Record = answer.Workload.Record
	}
	return claim
}

func ClaimOfCaller(caller ciphertoken.Caller) Claim {
	return Claim{Session: caller.Session, Record: caller.WorkloadRecord, PersonPod: caller.PersonPod, SandboxUID: caller.SandboxUID,
		Person: caller.Person, Thumbprint: caller.KeyThumbprint}
}

// Holds holds claim to its session's row on q, and answers the record of the assignment the
// session stands under: session/0 for a session of a broker token that no row names, which is
// admitted as it was before any row. share reads the row under its share lock (Store.Read).
//
// A workload session stands only while the row is the assignment it was admitted under, not
// released and in force: a move adds one to the row's version, so the old session is refused from
// the move's commit. A broker token's session that a row names stands only while the row is not
// released and names runtime pod, the Sandbox and the person the broker attests and, where it
// names a key, the key the token is bound to, and is in force.
func (s *Store) Holds(ctx context.Context, q Queryer, claim Claim, share bool) (string, error) {
	if claim.Session == "" {
		return "", nil
	}
	assignment, found, err := s.Read(ctx, q, claim.Session, share)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ciphertoken.ErrAssignmentsUnread, err)
	}
	if claim.Record == "" {
		if !found {
			return RecordOf(claim.Session, 0), nil
		}
		if assignment.Released {
			return "", ciphertoken.ErrAssignmentMissing
		}
		if assignment.Runtime != RuntimePod || !claim.PersonPod || claim.SandboxUID == "" || claim.SandboxUID != assignment.WorkloadUID ||
			!strings.EqualFold(PersonPrefix+claim.Person, assignment.Principal) ||
			(assignment.Thumbprint != "" && assignment.Thumbprint != claim.Thumbprint) {
			return "", ciphertoken.ErrAssignmentMismatch
		}
	} else {
		session, version, ok := parseRecord(claim.Record)
		switch {
		case !ok || session != claim.Session:
			return "", ciphertoken.ErrAssignmentMismatch
		case !found || assignment.Released:
			return "", ciphertoken.ErrAssignmentMissing
		case assignment.Version != version:
			return "", ciphertoken.ErrAssignmentMismatch
		}
	}
	if !assignment.InForce {
		return "", fencing(assignment)
	}
	return assignment.Record(), nil
}

// fencing is the refusal of an assignment that is not yet in force, with the wait its hold has
// left, and at least a second: the end of the old assignment's connections has no deadline to
// name.
func fencing(assignment Assignment) error {
	return &serverwait.Waited{
		Err:  fmt.Errorf("%w: %s is in force from %s", ciphertoken.ErrAssignmentFencing, assignment.Record(), assignment.InForceAt.Format(time.RFC3339)),
		Wait: max(assignment.Wait, time.Second),
	}
}
