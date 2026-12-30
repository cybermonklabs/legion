package githubauthority

import (
	"slices"
	"strings"
	"time"
)

const (
	VisibilityLifetime = 24 * time.Hour
	ProofLifetime      = time.Hour
	DenialRetry        = time.Minute
)

type Grant struct {
	VisibilityDecidedAt time.Time
	ProofMadeAt         time.Time
	TokenExpiresAt      time.Time
}

func (g Grant) Deadline() time.Time {
	deadline := g.VisibilityDecidedAt.Add(VisibilityLifetime)
	if g.ProofMadeAt.IsZero() {
		return deadline
	}
	if proof := g.ProofMadeAt.Add(ProofLifetime); proof.Before(deadline) {
		deadline = proof
	}
	if !g.TokenExpiresAt.IsZero() && g.TokenExpiresAt.Before(deadline) {
		deadline = g.TokenExpiresAt
	}
	return deadline
}

func (g Grant) Stands(now time.Time) bool {
	return now.Before(g.Deadline())
}

func (g Grant) Validity(now time.Time) time.Duration {
	left := g.Deadline().Sub(now)
	if left <= 0 {
		return 0
	}
	return left.Truncate(time.Millisecond)
}

func RetryDue(decidedAt, now time.Time) bool {
	return !now.Before(decidedAt.Add(DenialRetry))
}

type Visibility string

const (
	Public   Visibility = "PUBLIC"
	Private  Visibility = "PRIVATE"
	Internal Visibility = "INTERNAL"
)

var Visibilities = []Visibility{Public, Private, Internal}

func ParseVisibility(value string) (Visibility, bool) {
	if visibility := Visibility(strings.ToUpper(value)); slices.Contains(Visibilities, visibility) {
		return visibility, true
	}
	return "", false
}

type Reader struct {
	Linked         bool
	Key            ReaderKey
	TokenExpiresAt time.Time
	CachedAppOnly  bool
}

type ReaderKey struct {
	Issuer, Subject      string
	GitHubUserID         int64
	ConnectionGeneration int64
	TokenGeneration      int64
}

type ProofKey struct {
	ReaderKey
	Repository           string
	RepositoryGeneration int64
}

type Decision struct {
	Visibility Visibility
	DecidedAt  time.Time
	Generation int64
}

type Proof struct {
	Granted bool
	MadeAt  time.Time
}

type State struct {
	Now        time.Time
	Generation int64
	Decision   *Decision
	Reader     Reader
	Proof      *Proof
}

type Verdict int

const (
	Deny Verdict = iota
	Serve
	AskVisibility
	AskProof
)

func (v Verdict) String() string {
	switch v {
	case Deny:
		return "deny"
	case Serve:
		return "serve"
	case AskVisibility:
		return "ask visibility"
	case AskProof:
		return "ask proof"
	}
	return "verdict(?)"
}

func Judge(state State) (Verdict, Grant) {
	askVisibility := AskVisibility
	if state.Reader.CachedAppOnly {
		askVisibility = Deny
	}
	decision := state.Decision
	if decision == nil || decision.Generation != state.Generation {
		if state.Reader.Linked && state.Proof != nil && !state.Proof.Granted && !RetryDue(state.Proof.MadeAt, state.Now) {
			return Deny, Grant{}
		}
		return askVisibility, Grant{}
	}
	if decision.Visibility == "" {
		if RetryDue(decision.DecidedAt, state.Now) {
			return askVisibility, Grant{}
		}
		return Deny, Grant{}
	}
	grant := Grant{VisibilityDecidedAt: decision.DecidedAt}
	if !grant.Stands(state.Now) {
		return askVisibility, Grant{}
	}
	if decision.Visibility == Public {
		return Serve, grant
	}
	reader := state.Reader
	if !reader.Linked || reader.CachedAppOnly {
		return Deny, Grant{}
	}
	if !reader.TokenExpiresAt.IsZero() && !state.Now.Before(reader.TokenExpiresAt) {
		return Deny, Grant{}
	}
	proof := state.Proof
	if proof == nil {
		return AskProof, Grant{}
	}
	if !proof.Granted {
		if RetryDue(proof.MadeAt, state.Now) {
			return AskProof, Grant{}
		}
		return Deny, Grant{}
	}
	grant.ProofMadeAt, grant.TokenExpiresAt = proof.MadeAt, reader.TokenExpiresAt
	if !grant.Stands(state.Now) {
		return AskProof, Grant{}
	}
	return Serve, grant
}
