package router

import (
	"time"

	"github.com/sjawhar/envoy/internal/fanout/store"
)

// The bodies of the router's routes and of the owners' confirmations: Go types of this package
// while the router arm is a benchmark prototype, sent as JSON between replicas of one build.

// Step is what a route asks of a partition's owner.
type Step string

const (
	// StepCopy hands the owner a source of its partition: it takes it after every source routed to
	// it before, decides it and stores every copy and marker its admission allows, and confirms
	// StatusCopied, the source's copy step.
	StepCopy Step = "copy"
	// StepCommit asks the owner for a checkpoint through Route.Seq: it confirms StatusCommitted once
	// its copies and a checkpoint that passes every source routed to it are durable, the commit
	// step.
	StepCommit Step = "commit"
	// StepPresence and StepPosition hand the owner a write of envoy_presence or
	// envoy_session_positions of a key of its partition's sessions, or the mark that the router has
	// read the bucket to its tail; published with no answer.
	StepPresence Step = "presence"
	StepPosition Step = "position"
)

// Route is a route's body on RouteSubject(partition).
type Route struct {
	Step Step `json:"step"`
	// Term is the router's term.
	Term uint64 `json:"term"`
	// StreamID is the identity of ENVOY_NOTIFICATIONS the router reads, and Seq a copy step's source
	// there, or the source a commit step asks for a checkpoint through.
	StreamID string `json:"stream_id,omitempty"`
	Seq      uint64 `json:"seq,omitempty"`
	// After is the last source before Seq the router routed to the partition in its term, 0 for
	// none: no source between it and Seq concerns the partition, so an owner that has taken it
	// takes Seq next, and one that has not is behind.
	After uint64 `json:"after,omitempty"`
	// Write is a presence or position step's write.
	Write *Write `json:"write,omitempty"`
}

// Write is one value of envoy_presence or envoy_session_positions as the router's tail reader read
// it (store.TailValue).
type Write struct {
	Key         string    `json:"key,omitempty"`
	Data        []byte    `json:"data,omitempty"`
	Removes     bool      `json:"removes,omitempty"`
	Seq         uint64    `json:"seq,omitempty"`
	StoredAt    time.Time `json:"stored_at,omitzero"`
	InTail      bool      `json:"in_tail,omitempty"`
	ReachesTail bool      `json:"reaches_tail,omitempty"`
}

func writeOf(v store.TailValue) *Write {
	return &Write{Key: v.Key, Data: v.Data, Removes: v.Removes, Seq: v.Seq, StoredAt: v.StoredAt, InTail: v.InTail, ReachesTail: v.ReachesTail}
}

func (w Write) value() store.TailValue {
	return store.TailValue{Key: w.Key, Data: w.Data, Removes: w.Removes, Seq: w.Seq, StoredAt: w.StoredAt, InTail: w.InTail, ReachesTail: w.ReachesTail}
}

// Status is an owner's answer to a route.
type Status string

const (
	// StatusCopied answers a copy step: the owner has decided every source routed to it through the
	// route's, and stored what its admission allows; Seq is the last source it has settled.
	StatusCopied Status = "copied"
	// StatusCommitted answers a commit step: Seq is the checkpoint the owner committed.
	StatusCommitted Status = "committed"
	// StatusBehind answers a route whose After the owner has not taken: Seq is the last source it
	// has, after which the router routes it each later source of its partition again.
	StatusBehind Status = "behind"
	// StatusRefused answers a route the owner takes no part of: one below the router term it last
	// read, or of another stream identity than its own. Reason says which.
	StatusRefused Status = "refused"
	// StatusSent answers a tail request: the router has published the newest value of each of the
	// partition's keys, and the mark that the tail is read, on the partition's route subject.
	StatusSent Status = "sent"
)

// Confirmation is an owner's answer to a route, on the router connection's inbox, or the router's
// to a tail request.
type Confirmation struct {
	Status Status `json:"status"`
	// Partition and Term are the answering owner's partition and term.
	Partition uint32 `json:"partition"`
	Term      uint64 `json:"term,omitempty"`
	Seq       uint64 `json:"seq,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// TailRequest is a partition owner's request on TailSubject for the newest value of each of its
// partition's keys of envoy_presence and envoy_session_positions.
type TailRequest struct {
	Partition uint32 `json:"partition"`
}
