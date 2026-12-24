package marks

import (
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// EndSource is where an end came from: OwnerKey, OperatorKey, Retire or OwnRetirement.
type EndSource interface{ isEndSource() }

// OwnerKey is the owner's end key end.<owner>.<sid>.
type OwnerKey struct {
	Owner string
	End   native.MarkEnd
}

// OperatorKey is the operator's end key end.<owner>.<sid>.op.
type OperatorKey struct {
	Owner string
	End   native.MarkEnd
}

// Retire is the move back's retire: an end (m) of the standing mark.
type Retire struct{}

// OwnRetirement is the session's own stored retirement of the mark's contexts: an end (c) of the
// standing mark.
type OwnRetirement struct{}

func (OwnerKey) isEndSource()      {}
func (OperatorKey) isEndSource()   {}
func (Retire) isEndSource()        {}
func (OwnRetirement) isEndSource() {}

// Wire is a stored context head's wire status: WireRegistered or WireRetired.
type Wire int

const (
	WireRegistered Wire = iota + 1
	WireRetired
)

// StoredHead is a session's stored context head as an end reads it, apart from the core's
// forwarding status: its revision, its raw wire status, whether it keeps a loss mark, and its
// authority.
type StoredHead struct {
	Context   string
	Revision  uint64
	Wire      Wire
	Lost      bool
	Authority Authority
}

// EndInput is an end as the partition applies it.
type EndInput struct {
	Session string
	Source  EndSource
	// At is the end's application time and Position the source position it applies at.
	At       time.Time
	Position native.MarkPosition
	// Term is the owner's term that a record written now carries.
	Term native.MarkTerm
	// Heads are the session's stored context heads, read under HeadsAt, KV_envoy_context_records'
	// identity and last sequence.
	Heads   []StoredHead
	HeadsAt native.MarkPosition
	Pending Pending
	// Answered is whether the end's answered key names this end key's sequence under
	// envoy_session_ends' current identity.
	Answered bool
}

// Retirement is a request to retire Context, whose head the end read at Revision.
type Retirement struct {
	Context  string
	Revision uint64
}

// EndDecision is ApplyEnd's decision: Wait or an EndAct.
type EndDecision interface{ isEndDecision() }

// Wait applies nothing: the end stays in the retry list.
type Wait struct{}

// EndAct is an end's application.
type EndAct struct {
	// Write is the record the end writes, nil where it writes none. Where EndsPending, the write
	// expects Revision, the written-back view's, and ends that view.
	Write       *native.MarkRecord
	Revision    uint64
	EndsPending bool
	// Answer is the end's answer, nil where it has none yet (AnswerAfterHeld) or none at all.
	Answer *native.EndAnswer
	// Requests are the retirements the end owes; Held, the unanswered contexts read again until
	// they answer, each of which could still be the end's.
	Requests []Retirement
	Held     []string
	// AnswerAfterHeld holds the answer of an end that ends no record until Held have answered.
	AnswerAfterHeld bool
}

func (Wait) isEndDecision()   {}
func (EndAct) isEndDecision() {}

// ApplyEnd decides the end in over cur.
func ApplyEnd(cur Current, in EndInput) EndDecision {
	return nil
}
