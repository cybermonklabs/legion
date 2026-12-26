package router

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
	// takes Seq next, and one that has not is behind. Where the router's checkpoint lay below
	// ENVOY_NOTIFICATIONS' first sequence at its activation, After names the sequence before that
	// first until the router routes the partition a source: an owner whose last source lies below
	// an After the stream no longer holds takes the sources between as gone, behind a retention
	// marker, and is not behind. A commit step's After is the last source the owner confirmed of
	// those routed to it, past Seq where it confirmed sources above one of another partition that
	// waits for its confirmation.
	After uint64 `json:"after,omitempty"`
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
)

// Confirmation is an owner's answer to a route, on the router connection's inbox.
type Confirmation struct {
	Status Status `json:"status"`
	// Partition and Term are the answering owner's partition and term.
	Partition uint32 `json:"partition"`
	Term      uint64 `json:"term,omitempty"`
	Seq       uint64 `json:"seq,omitempty"`
	Reason    string `json:"reason,omitempty"`
}
