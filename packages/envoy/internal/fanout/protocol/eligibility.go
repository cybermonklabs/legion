package protocol

import (
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The core's value of a context: one sourced head of envoy_context_records as the store's
// head-record adapter read it (ContextRecord), and the state in force it leaves (ContextState).

// Scope is a context's token answer as its context id hashes it: the canonical scope, whether it is
// read-only or approve-only, and its projects, each once. The core holds no rule of what a scope
// permits: it asks Config.ScopePermits at each decision.
type Scope struct {
	Scope       string
	ReadOnly    bool
	ApproveOnly bool
	Projects    []string
}

// ProjectVisibility is one read of a project's visibility: native.ProjectVisibilityPublic or
// native.ProjectVisibilityPrivate, a project the record names closing, or by a word the reader does
// not know, read as private; and the revision of the project record that set it, 0 where the record
// names none.
type ProjectVisibility struct {
	Visibility native.ProjectVisibility
	Revision   uint64
}

// ScopePermits is the contracts' predicate of what a token answer's scope permits a copy to
// carry, native.ScopePermits, which production binds and every reader of a copy's scope calls. A
// GitHub copy's repository authority is the core's own check, which asks the predicate for each
// project the set in force names.
type ScopePermits func(scope string, readOnly bool, approveOnly bool, projects []string, originProject string, originSubject string, originVisibility native.ProjectVisibility) bool

// PublisherSourceAllowed is the contracts' lane table, native.PublisherSourceAllowed, which
// production binds: whether an envelope naming source, "" for none, may stand on originSubject, the
// subject on which it was first published. The core names no lane of its own.
type PublisherSourceAllowed func(source, originSubject string) bool

// ContextRecord is one record of a context's head subject, notifications.envoy.context.<sid>.<ctx>,
// as the head-record adapter took it: a value of the context's head key that the bucket's source
// stored, its epoch and its revision in the bucket, and what the adapter read beside it from the
// bucket. The record's sequence and stored time are those of the Source that carries it. A message
// on a head subject that is no record (one the source did not store, a delete or purge marker) is
// no ContextRecord: the adapter hands the core none.
type ContextRecord struct {
	// Epoch is the epoch of the bucket's source that stored the record, the n of its consumer
	// envoy_context_heads_<n>, and Revision the head key's revision it holds, its sequence in the
	// bucket's stream. Both come from the record's Nats-Stream-Source header.
	Epoch, Revision uint64
	// Head is the head the record holds; nil for a creation record, which never takes effect.
	Head *listenerwire.CatchupContextHead
	// Scope is the context's scope, read from its authority parts, whose concatenation hashes to
	// ctx; nil where the adapter read none, which it does only for a head that copies nothing (a
	// retirement or a loss mark) and whose parts the bucket does not hold.
	Scope *Scope
	// Texts is the text of each topic digest the head names (its followed, accepted and touched
	// topics), by digest, read from its key <ckey>.topic.<digest>. A followed topic of a head the
	// context takes copies by always has its text; a touched topic whose key the bucket no longer
	// holds has none.
	Texts map[string]string
	// Resolution is the resolver's result for the registration Head names
	// (contextstate.ResolveRegistrationFrom), which the arm's adapter gives each head that is
	// registered and carries no lost (store.HeadRecords.Resolve): a pair puts the registration in
	// force from that pair, and unknown makes the context lost. A head with none takes its
	// registration at the record's own sequence.
	Resolution *listenerwire.CatchupResolutionResult
}

// IsRegistration reports whether the record's head names a registration as its newest change.
func (r ContextRecord) IsRegistration() bool {
	return r.Head != nil && r.Head.Change.Kind == listenerwire.CatchupChangeRegistration
}

func (r ContextRecord) resolvedPair() (native.ContextRetirementPair, bool) {
	if r.Resolution == nil || r.Resolution.Outcome != listenerwire.CatchupResolutionPair || r.Resolution.Pair == nil {
		return native.ContextRetirementPair{}, false
	}
	return *r.Resolution.Pair, true
}

func (r ContextRecord) unresolved() bool {
	return r.Resolution != nil && r.Resolution.Outcome == listenerwire.CatchupResolutionUnknown
}

// StatusLost is the status of a context whose head in force carries a loss mark, or whose
// registration the resolver gives unknown: it is copied nothing until a registration ends the
// loss. A context no head speaks for has no state at all.
const StatusLost = listenerwire.FanoutContextStatusUnknown

// ContextState is one context's state, as the head in force on its subject and the newest head the
// owner read leave it, and its absence clock. The partition's state batch stores it as
// listenerwire.FanoutContextState, with its topics by digest and its scope by the count of its
// authority parts; an owner that recovers it reads Scope and Topics again from the bucket.
type ContextState struct {
	// Status is what the head in force says: registered, retired, or StatusLost for a lost
	// context.
	Status listenerwire.FanoutContextStatus
	// Change is the change in force: a later head whose newest change is this one takes no effect,
	// unless its resolution moves the registration's pair.
	Change string
	// UnknownUntil is the change whose record ends a start's unknown state (RetainedState), with
	// Status StatusLost; "" outside one.
	UnknownUntil string
	// Cut is the registration in force's cut, the sequence of the pair the resolver gave it
	// (ContextRecord.Resolution), or of its record where it gave none; RetiredSeq the sequence the
	// retirement in force took effect at, 0 while none is.
	Cut, RetiredSeq uint64
	// CutStreamID, RegistrationOrigin and RegistrationRevision are, with Cut, what the registration
	// in force's marker names (Write.Source, Write.RegistrationOrigin and Write.RegistrationRevision),
	// so a rebuild can store that marker again without the registration's record: set while the
	// context is registered, from the marker its registration owed, or from a later head that
	// carries the registration's identity revision and resolved pair, so they name that marker
	// exactly; empty where no head gave them so, and once the context is no longer registered. A
	// head that moves a registered context's cut owes a marker at the new pair, so Cut stays that
	// marker's sequence.
	CutStreamID          string
	RegistrationOrigin   string
	RegistrationRevision uint64
	// Revision and Epoch are those of the newest head the owner read of the context, the revision a
	// retirement request names.
	Revision, Epoch uint64
	// Parts is the number of the context's authority parts, and Scope what they hold.
	Parts uint64
	Scope Scope
	// Unhydrated keeps valid saved metadata nonforwarding until its scope and every followed
	// topic text have been verified. It is derived from bucket reads, never serialized or a loss.
	Unhydrated bool
	// LivePending means the saved replay baseline has not yet reconstructed the current head.
	LivePending bool
	// Accepted is the digest of each topic of the registration in force's accepted set, and Follows
	// of each topic the head in force follows, each in ascending order; Topics is the text of each
	// of Follows, in the same order.
	Accepted, Follows []string
	Topics            []string
	// Absence is the context's absence clock: stream time its session has been absent while an
	// owner was active, paused across owner outages.
	Absence time.Duration
}
