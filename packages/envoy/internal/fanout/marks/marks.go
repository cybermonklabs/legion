// Package marks is fan-out's mark core: every decision of a mark, an end, a context's release, an
// end (c), a reconcile and a lane message's id, as functions of values. It reads no clock, no store
// and no series, and starts no goroutine: each time it weighs is a stored time its caller gives, and
// where a rule needs a read its input marks not read, the decision names the read and the caller
// decides again once it has it.
//
// A record and a tombstone are never given together (Current), a pending view is one of four forms
// (Pending), and each authority a decision reads is decoded, unanswered or void (Authority), so no
// caller can pass a combination the rules do not decide.
package marks

import (
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// EarliestFrontierAt is the earliest time an ends frontier holds, one nanosecond after Go's zero
// time, which the checkpoint's codec refuses.
var EarliestFrontierAt = time.Time{}.Add(time.Nanosecond)

// tombstoneEndCase is the case a late mark at a tombstone is answered ended with, since
// native.MarkTombstone holds no case of its own.
const tombstoneEndCase = native.MarkEndCaseB

// Current is what stands at the session's record key: exactly one of NoRecord, Record and
// Tombstone, the last read from the session's copy where no record stands.
type Current interface{ isCurrent() }

// NoRecord is a session with no record and no tombstone.
type NoRecord struct{}

// Record is the session's record.
type Record struct{ native.MarkRecord }

// Tombstone is the copy of the session's deleted record, where no record stands.
type Tombstone struct{ native.MarkTombstone }

func (NoRecord) isCurrent()  {}
func (Record) isCurrent()    {}
func (Tombstone) isCurrent() {}

// Pending is the session's pending view: NotPending, PendingOwnPut, PendingWrittenBack or
// ReconcileUnsettled.
type Pending interface{ isPending() }

// InFlight is a pending view that a MarkView holds: PendingOwnPut or PendingWrittenBack.
type InFlight interface {
	Pending
	isInFlight()
}

// NotPending is a session whose view no write holds.
type NotPending struct{}

// PendingOwnPut is this process's own put of the session's record, still in flight.
type PendingOwnPut struct{}

// PendingWrittenBack is a start's or takeover's write-back of Mark, whose deposed write may still
// land at Revision, the record's revision the reconcile read, 0 where it read none.
type PendingWrittenBack struct {
	Mark     native.MarkPending
	Revision uint64
}

// ReconcileUnsettled is a session whose listed copy the start's reconcile has not yet settled.
type ReconcileUnsettled struct{}

func (NotPending) isPending()         {}
func (PendingOwnPut) isPending()      {}
func (PendingWrittenBack) isPending() {}
func (ReconcileUnsettled) isPending() {}

func (PendingOwnPut) isInFlight()      {}
func (PendingWrittenBack) isInFlight() {}

// Authority is a live context's authority as a decision reads it: Decoded, Unanswered or Void.
type Authority interface{ isAuthority() }

// Decoded is an authority whose parts decode against its context id, so it holds for that session
// and context id at every head revision.
type Decoded struct{ native.ContextAuthority }

// Unanswered is an authority whose part read did not answer, or whose parts read absent with no
// fenced leader confirmation.
type Unanswered struct{ Context string }

// Void is an authority whose parts answer and do not decode, or whose absence the leader confirms
// with a fence. It names no owner, no binding and no project list.
type Void struct{ Context string }

func (Decoded) isAuthority()    {}
func (Unanswered) isAuthority() {}
func (Void) isAuthority()       {}
