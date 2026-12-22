// Package githubauthority is the evidence a GitHub snippet read stands on, and the bounds of that
// evidence: a repository's visibility decision, a private reader's proof, and a definitive denial,
// each with the time GitHub gave it, and the one rule (Judge) that decides from them whether a
// read serves lines, asks GitHub one shared question, or serves none.
//
// Every time here is one Postgres gave: a decision's validation time is the database's clock when
// the read that made it began, and a read judges it against the database's now(), so every
// Dispatch process agrees on when a bound ends whatever its host's clock says. Nothing here reads
// a clock or a database: the api package reads the durable state and gives it to Judge.
package githubauthority

import (
	"slices"
	"strings"
	"time"
)

const (
	// VisibilityLifetime is how long a repository's visibility decision stands from the moment
	// GitHub gave it: twenty-four hours, for a repository whose events reach Dispatch and for one
	// whose events do not. A repository event ends a decision earlier (its invalidation
	// generation moves); a cache hit never extends it.
	VisibilityLifetime = 24 * time.Hour
	// ProofLifetime is how long a private reader's proof stands from the moment GitHub gave it:
	// one hour, and never past the expiry of the access token the proof was made with.
	ProofLifetime = time.Hour
	// DenialRetry is how long a definitive denial stands before GitHub is asked again: a
	// reader's token that may not read the repository, or a repository answer that named no
	// visibility. One minute, the preview retry scale, so access GitHub grants later is not
	// hidden for long.
	DenialRetry = time.Minute
)

// Grant is the evidence one answer of lines stands on. VisibilityDecidedAt is when GitHub
// confirmed the repository's visibility. ProofMadeAt is when GitHub confirmed, under the reader's
// own token, that the reader may read a PRIVATE or INTERNAL repository; it is zero for a PUBLIC
// repository, which needs no proof. TokenExpiresAt is when the access token that proof was made
// with expires; it is zero for a token that does not expire, and it bounds only a proof.
type Grant struct {
	VisibilityDecidedAt time.Time
	ProofMadeAt         time.Time
	TokenExpiresAt      time.Time
}

// Deadline is the first instant at which the grant no longer stands: the earliest of the
// visibility decision's end, the proof's end and the token's expiry.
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

// Stands reports whether the grant stands at now: strictly before its deadline. At the deadline
// itself it no longer stands.
func (g Grant) Stands(now time.Time) bool {
	return now.Before(g.Deadline())
}

// Validity is what remains of the grant at now, rounded down to whole milliseconds, and zero once
// it no longer stands: the value the snippet route sends in X-Dispatch-Snippet-Validity-Ms, which
// is never a fresh lifetime.
func (g Grant) Validity(now time.Time) time.Duration {
	left := g.Deadline().Sub(now)
	if left <= 0 {
		return 0
	}
	return left.Truncate(time.Millisecond)
}

// RetryDue reports whether a denial GitHub gave at decidedAt may be asked again at now: at
// DenialRetry after it, or later.
func RetryDue(decidedAt, now time.Time) bool {
	return !now.Before(decidedAt.Add(DenialRetry))
}

// Visibility is a repository's visibility as GitHub names it in GraphQL.
type Visibility string

const (
	Public   Visibility = "PUBLIC"
	Private  Visibility = "PRIVATE"
	Internal Visibility = "INTERNAL"
)

// Visibilities are every visibility ParseVisibility reads. A Decision stores one of them, or "" for
// an answer that named no visibility, which grants nothing.
var Visibilities = []Visibility{Public, Private, Internal}

// ParseVisibility reads GitHub's spelling of a visibility, GraphQL's PUBLIC or REST's public, and
// answers false for any other value, an empty one included: a value it cannot read names no
// visibility, which grants nothing.
func ParseVisibility(value string) (Visibility, bool) {
	if visibility := Visibility(strings.ToUpper(value)); slices.Contains(Visibilities, visibility) {
		return visibility, true
	}
	return "", false
}

// Reader is whose authority a snippet read judges. A Reader with Linked false is the public-only
// path: a machine credential, a header identity, a browser session with no verified principal, and
// a verified principal with no current GitHub connection all read PUBLIC repositories alone.
// Linked is a verified browser principal whose GitHub connection is connected: Key names its
// proofs, and TokenExpiresAt is when its access token expires, zero for one that does not.
type Reader struct {
	Linked         bool
	Key            ReaderKey
	TokenExpiresAt time.Time
}

// ReaderKey is the part of a proof's key that names its reader: the immutable verified principal
// (its issuer and subject), the numeric GitHub user its connection links, and the connection's and
// the token's generations. An unlink, a relink or a revocation moves the connection generation, and
// a token rotation moves the token generation, so a proof made before either names another key.
type ReaderKey struct {
	Issuer, Subject      string
	GitHubUserID         int64
	ConnectionGeneration int64
	TokenGeneration      int64
}

// ProofKey is the whole key of one private reader's proof: its reader, the repository, and the
// repository's invalidation generation when the proof was made. A proof is never shared with
// another key, so one person's proof never serves another reader, and an event that moves the
// repository's generation ends every proof made before it.
type ProofKey struct {
	ReaderKey
	Repository           string
	RepositoryGeneration int64
}

// Decision is a repository's visibility decision as durable state holds it. Visibility is empty
// for a GitHub answer that named the repository and no visibility (a missing or null visibility),
// which is a denial of the repository until DenialRetry. DecidedAt is when the read that made it
// began, and Generation the repository's invalidation generation when it began.
type Decision struct {
	Visibility Visibility
	DecidedAt  time.Time
	Generation int64
}

// Proof is a private reader's proof as durable state holds it for one ProofKey: Granted where
// GitHub confirmed under the reader's own token that the reader reads the PRIVATE or INTERNAL
// repository, and false for a definitive denial (GitHub answered no repository to that token).
// MadeAt is when the read that made it began.
type Proof struct {
	Granted bool
	MadeAt  time.Time
}

// State is what Judge reads of one read: the database's now, the repository's current invalidation
// generation, its visibility decision (nil where none was made), the reader, and the reader's proof
// over the repository at the current generations (nil where none was made, and always nil for a
// reader that is not linked).
type State struct {
	Now        time.Time
	Generation int64
	Decision   *Decision
	Reader     Reader
	Proof      *Proof
}

// Verdict is what a read does next.
type Verdict int

const (
	// Deny serves no lines and asks GitHub nothing.
	Deny Verdict = iota
	// Serve serves lines on the grant Judge answers.
	Serve
	// AskVisibility asks GitHub the repository's visibility once, shared by every reader of the
	// repository: there is no decision at the current generation, it has run out, or it is a
	// denial whose minute has passed. A cold file read asks it in the same request.
	AskVisibility
	// AskProof asks GitHub once, under the reader's own token, whether the reader reads the
	// PRIVATE or INTERNAL repository, shared by that reader's requests alone.
	AskProof
)

// String names the verdict for a log line or a test's message.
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

// Judge decides a read from state. A decision made at another invalidation generation, one that
// has run out and a denial whose minute has passed ask the repository's visibility again; a denial
// within its minute denies. A PUBLIC decision serves every reader. A PRIVATE or INTERNAL decision
// serves only a linked reader with a current proof made under that reader's own token: a reader
// that is not linked, and a linked reader whose token has expired, are denied; a reader with no
// proof, or whose proof ran out within its token's life, or whose denial's minute has passed, asks
// for a proof; a denial within its minute denies. Equality at any deadline ends what it bounds.
// The grant Judge answers with Serve carries the original validation times, so the validity a
// response sends counts down from them.
func Judge(state State) (Verdict, Grant) {
	decision := state.Decision
	if decision == nil || decision.Generation != state.Generation {
		if state.Reader.Linked && state.Proof != nil && !state.Proof.Granted && !RetryDue(state.Proof.MadeAt, state.Now) {
			return Deny, Grant{}
		}
		return AskVisibility, Grant{}
	}
	if decision.Visibility == "" {
		if RetryDue(decision.DecidedAt, state.Now) {
			return AskVisibility, Grant{}
		}
		return Deny, Grant{}
	}
	grant := Grant{VisibilityDecidedAt: decision.DecidedAt}
	if !grant.Stands(state.Now) {
		return AskVisibility, Grant{}
	}
	if decision.Visibility == Public {
		return Serve, grant
	}
	reader := state.Reader
	if !reader.Linked {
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
		// The decision stands (above) and the token has not expired (above), so the proof's own
		// hour is what ended.
		return AskProof, Grant{}
	}
	return Serve, grant
}
