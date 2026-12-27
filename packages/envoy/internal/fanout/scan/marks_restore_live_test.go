//go:build natslive

package scan_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// plantedAt is when a planted end, tombstone or answered key was written: an hour before the test, so
// no keep counted from it has passed, on whatever day the test runs.
var plantedAt = time.Now().UTC().Truncate(time.Second).Add(-time.Hour)

// earlierTerm is a term of an earlier owner of the partition, which no activation of a test takes.
var earlierTerm = native.MarkTerm{Counter: 1, StreamID: "FANOUT-EARLIER"}

// positionOf is m's source as a position of the partition's stream.
func positionOf(m native.MarkPosition) protocol.Position {
	return protocol.Position{StreamID: m.StreamID, Seq: m.Seq}
}

// awaitWrittenBack waits until p's view of sid stands pending on the written-back mark of N n.
func awaitWrittenBack(t *testing.T, p *scan.Partition, sid string, n uint64) marks.PendingWrittenBack {
	t.Helper()
	return testwait.Until(t, "the written-back view of "+sid+" to stand pending", func() (marks.PendingWrittenBack, bool) {
		wb, ok := p.MarkPending(sid).(marks.PendingWrittenBack)
		return wb, ok && wb.Mark.N == n
	})
}

// A copy that an earlier term wrote, newer than its record, is written back at a plain start: a
// create's to its prior, the tombstone it replaced, and a raise's from the record, each keeping the
// mark as pending, with no record written forward; the session's view stands pending on that mark,
// SetPending at its source, until the owner's retry of the same N applies it again, which writes the
// copy from the record and ends the pending view. With part (2) bound as the service binds it, a
// raise whose owner crashed before its record keeps that owner's checkpoint below the mark, so after
// the restart writes the raise back from the record the replay at P writes the raised record and is
// the mark's one answer (CR5).
func TestACopyNewerThanItsRecordIsWrittenBackAtAPlainStart(t *testing.T) {
	t.Parallel()
	t.Run("a create and a raise an earlier term wrote", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		created, raised := w.sessionIn(t, "ses_back_create", 0), w.sessionIn(t, "ses_back_raise", 0)
		w.owned(t, created, ctxN(1), 1)
		w.owned(t, raised, ctxN(1), 1)

		prior := native.MarkTombstone{
			Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: 1, Case: native.MarkEndCaseA, N: 1,
			DeletedAt: plantedAt, Version: 2, Term: earlierTerm,
		}
		create := standingRecord(w.notifications, 2, 2)
		create.Version, create.Term = 3, earlierTerm
		w.putCopy(t, created, native.MarkCopy{Record: &create, Prior: &prior})

		held := standingRecord(w.notifications, 1, 1)
		w.putMarkRecord(t, raised, held)
		raise := standingRecord(w.notifications, 2, 3)
		raise.Version, raise.Term = 2, earlierTerm
		w.putCopy(t, raised, native.MarkCopy{Record: &raise})

		seam := &scan.RecordingPendingSeam{}
		cfg := marksOn()
		cfg.Pending = seam
		p := w.startMarked(t, w.marksConfig("fanout-a", cfg))

		awaitWrittenBack(t, p, created, 2)
		if wb := awaitWrittenBack(t, p, raised, 2); wb.Revision == 0 {
			t.Errorf("the raise's written-back view names revision 0, want the record's revision it read")
		}
		if c, ok := w.copyOf(t, created); !ok || c.Record != nil || c.Tombstone == nil || *c.Tombstone != prior || c.Pending == nil || c.Pending.N != 2 || c.Pending.Source != create.Source {
			t.Errorf("the create's copy is %+v (found %t), want its prior tombstone holding the create of N 2 as pending", c, ok)
		}
		if rec, _, ok := w.record(t, created); ok {
			t.Errorf("the create's record is %+v, want none: a write-back writes nothing forward", rec)
		}
		if c, ok := w.copyOf(t, raised); !ok || c.Record == nil || c.Record.N != 1 || c.Record.Version != held.Version || c.Pending == nil || c.Pending.N != 2 {
			t.Errorf("the raise's copy is %+v (found %t), want the record of N 1 holding the raise of N 2 as pending", c, ok)
		}
		if rec, _, ok := w.record(t, raised); !ok || rec.N != 1 || rec.Version != held.Version {
			t.Errorf("the raise's record is %+v (found %t), want the record of N 1 unchanged", rec, ok)
		}
		for sid, at := range map[string]native.MarkPosition{created: create.Source, raised: raise.Source} {
			if !slices.Contains(seam.Calls(), scan.PendingCall{Sid: sid, Pos: positionOf(at)}) {
				t.Errorf("the pending seam took %+v, want SetPending of %s at its written-back mark's source %+v", seam.Calls(), sid, at)
			}
		}

		for _, sid := range []string{created, raised} {
			if answer := w.markAnswered(t, sid, 1, 2); answer.Applied == nil {
				t.Fatalf("the owner's retry of N 2 of %s is answered %+v, want applied", sid, answer)
			}
			rec := w.awaitRecord(t, sid, 2)
			testwait.Until(t, "the copy of "+sid+" to be written from its record", func() (native.MarkCopy, bool) {
				c, ok := w.copyOf(t, sid)
				return c, ok && c.Record != nil && c.Record.Version == rec.Version && c.Pending == nil
			})
			testwait.Until(t, "EndPending of "+sid, func() ([]scan.PendingCall, bool) {
				return seam.Calls(), slices.Contains(seam.Calls(), scan.PendingCall{Sid: sid, End: true})
			})
			if pending, ok := p.MarkPending(sid).(marks.PendingWrittenBack); ok {
				t.Errorf("after the owner's retry the view of %s stands pending on %+v", sid, pending)
			}
		}
	})

	t.Run("a raise's replay at P, part (2) bound as the service binds it", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_back_raise_replayed", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		held := standingRecord(w.notifications, 1, 1)
		w.putMarkRecord(t, sid, held)
		w.putCopy(t, sid, native.MarkCopy{Record: &held})
		id, at := w.crashedHeldBelow(t, "fanout-a", 1, 2, 0, c)
		replay := w.startHoldingReplay(t, "fanout-a", sid)
		if got, ok := w.copyOf(t, sid); !ok || got.Record == nil || got.Record.N != 1 || got.Record.Version != held.Version || got.Pending == nil || got.Pending.N != 2 {
			t.Fatalf("once the restart's reconcile settled the session the copy is %+v (found %t), want the record of N 1 holding the raise of N 2 as pending", got, ok)
		}
		if rec, _, ok := w.record(t, sid); !ok || rec.N != 1 || rec.Version != held.Version {
			t.Fatalf("once the restart's reconcile settled the session the record is %+v (found %t), want the record of N 1 unchanged", rec, ok)
		}
		replay()
		w.requireReplayed(t, sid, id, 2, at)
	})
}

// A deposed owner's create that lands after the start's write-back is copied: the reconcile wrote
// the crashed create back to the key that holds pending alone and set the view pending, and the
// partition's next leader read of the record, within its one-second backoff, finds the create
// landed, writes the copy from the record, which removes pending, sets the view standing from it
// and ends the pending view.
func TestADeposedOwnersLateCreateIsCopied(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_late_create", 0)
	w.owned(t, sid, ctxN(1), 1)
	create := standingRecord(w.notifications, 1, 1)
	create.Term = earlierTerm
	w.putCopy(t, sid, native.MarkCopy{Record: &create})
	seam := &scan.RecordingPendingSeam{}
	cfg := marksOn()
	cfg.Pending = seam
	p := w.startMarked(t, w.marksConfig("fanout-a", cfg))
	awaitWrittenBack(t, p, sid, 1)
	if c, ok := w.copyOf(t, sid); !ok || c.Record != nil || c.Tombstone != nil || c.Pending == nil || c.Pending.N != 1 {
		t.Fatalf("the crashed create's copy is %+v (found %t), want the key holding its pending create alone", c, ok)
	}

	landed := w.putMarkRecord(t, sid, create)
	got := testwait.Until(t, "the copy to be written from the late create's record", func() (native.MarkCopy, bool) {
		c, ok := w.copyOf(t, sid)
		return c, ok && c.Record != nil && c.Pending == nil
	})
	if got.Record.N != 1 || got.Record.Version != create.Version || got.Record.Term != create.Term {
		t.Errorf("the copy holds %+v, want the late create's record", *got.Record)
	}
	testwait.Until(t, "EndPending once the late create is copied", func() ([]scan.PendingCall, bool) {
		return seam.Calls(), slices.Contains(seam.Calls(), scan.PendingCall{Sid: sid, End: true})
	})
	if v, ok := p.MarkView(sid).(protocol.Standing); !ok || v.Record.N != 1 {
		t.Errorf("the view is %+v, want standing on the late create's record", p.MarkView(sid))
	}
	if rec, revision, ok := w.record(t, sid); !ok || revision != landed {
		t.Errorf("the record is %+v at %d (found %t), want the late create at %d left as it landed", rec, revision, ok, landed)
	}
}
