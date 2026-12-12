package protocol

import (
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The context record a source on notifications.envoy.context.<sid>.<ctx> holds, as a value of the
// core's own, and the rule in force.

// RecordKind is the operation that stored a context record.
type RecordKind string

const (
	// RecordRegistration registers the context: its record names the cut, scope and accepted topics.
	RecordRegistration RecordKind = "registration"
	// RecordFollow and RecordUnfollow change the accepted topics.
	RecordFollow   RecordKind = "follow"
	RecordUnfollow RecordKind = "unfollow"
	// RecordRetirement is catch-up's retirement of the context.
	RecordRetirement RecordKind = "retirement"
	// RecordOwnerRetirement is a fan-out owner's retirement of an absent context, which takes
	// effect only when the record it names comes just before it on the context's subject.
	RecordOwnerRetirement RecordKind = "owner_retirement"
)

// Scope is a context's token answer as its context id hashes it: the canonical scope, whether it is
// read-only, and its projects, each once. The core holds no rule of what a scope permits: it asks
// Config.ScopePermits at each decision.
type Scope struct {
	Scope    string
	ReadOnly bool
	Projects []string
}

// Visibility is an origin project's visibility, as the project's reader answers it.
type Visibility string

const (
	VisibilityPublic  Visibility = "public"
	VisibilityPrivate Visibility = "private"
	// VisibilityUnknown is the answer of a reader that could not read the project's visibility.
	VisibilityUnknown Visibility = "unknown"
	// VisibilityNoProject is what the core passes for a copy of no origin project, whose
	// visibility it reads from no reader.
	VisibilityNoProject Visibility = ""
)

// VisibilityReader reads a project's visibility for the scope predicate, answering
// VisibilityUnknown when it cannot read it.
type VisibilityReader interface {
	Visibility(project string) Visibility
}

// ScopePermits reports whether a context of a token answer's scope, read_only and projects may take
// a copy of origin project originProject, empty for none, origin subject originSubject, and the
// origin project's visibility: the one predicate the contracts declare beside the token answer,
// which every reader of a copy's scope calls.
type ScopePermits func(scope string, readOnly bool, projects []string, originProject, originSubject string, visibility Visibility) bool

// ContextRecord is a context record as the store's adapter reads it from the stored record, for the
// core: its kind, the cut, scope and accepted topics it holds, the transfer a registration
// activates, and the record an owner retirement names. A rewrite that repeats the record in force
// repeats each of them, its cut included. The record's sequence and stored time are those of the
// Source that carries it.
type ContextRecord struct {
	Kind RecordKind
	// Cut is the sequence of the registration in force: a registration's own sequence, which a
	// registration may leave 0 to mean its own.
	Cut uint64
	// Scope and Topics are the scope and accepted topic set the record holds.
	Scope  Scope
	Topics []string
	// Transfer is the transfer a registration activates: its start, floor_unknown and followed
	// subjects, copied from the transfer key; nil on every other record.
	Transfer *native.TransferRegistration
	// NamedSeq is an owner retirement's named record: the newest record of the context's subject the
	// owner read.
	NamedSeq uint64
}

// StatusUnknown is the status of a context no record in force speaks for.
const StatusUnknown listenerwire.FanoutContextStatus = ""

// ContextState is one context's eligibility and absence, as the record in force on its subject
// says.
type ContextState struct {
	// Status is what the record in force says: registered, retired, or StatusUnknown with none.
	Status listenerwire.FanoutContextStatus
	// RecordSeq is the sequence of the record in force, and LastSeq that of the newest record of the
	// context's subject, of any kind, which an owner retirement must name to take effect.
	RecordSeq uint64
	LastSeq   uint64
	// Cut, Scope and Topics are the record in force's.
	Cut    uint64
	Scope  Scope
	Topics []string
	// Absence is the context's absence clock: stream time its session has been absent while an
	// owner was active, paused across owner outages.
	Absence time.Duration
}
