//go:build natslive

package scan_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// An end refused for room, then the owner's next mark, a raise, refused for room, then a restart:
// the raise's write-back keeps the copy as the end left it, the record ended at the end write's
// version, above the record's, so the copy stays newer than its record (CR4); the restart's
// reconcile writes that end forward from the copy, its put refused while the bucket is full and put
// again until room frees and it lands, the session unsettled meanwhile, so the stored end waits and
// is then answered ended (a).
func TestARefusedRetakeKeepsAPendingEnd(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{MarksMaxBytes: 64 << 10})
	sid := w.sessionIn(t, "ses_refused_retake", 0)
	w.owned(t, sid, ctxN(1), 1)
	a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
	awaitGate(t, a.Partition)
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
	applied := w.awaitRecord(t, sid, 1)
	filler := w.fillMarks(t)
	w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
	end := testwait.Until(t, "the refused end's copy", func() (native.MarkRecord, bool) {
		c, ok := w.copyOf(t, sid)
		if !ok || c.Record == nil || c.Record.Ended == nil {
			return native.MarkRecord{}, false
		}
		return *c.Record, true
	})
	raise, p := w.mark(t, sid, 1, 2)
	if answer := w.awaitAnswer(t, sid, raise); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalFull {
		t.Fatalf("the owner's next mark is answered %+v, want refused: full", answer)
	}
	if c, ok := w.copyOf(t, sid); !ok || c.Record == nil || !sameMark(*c.Record, end) || c.Record.Ended == nil || c.Record.Version <= applied.Version {
		t.Errorf("after the raise's write-back the copy is %+v (found %t), want the end at its write's version %d, above the record's %d", c, ok, end.Version, applied.Version)
	}
	w.requireStanding(t, "with the end and the raise refused", sid, 1)
	w.awaitCheckpoint(t, 0, p)
	a.crash()

	restarted, _ := w.startOwner(t, "fanout-a", 0)
	testwait.Until(t, "the restart's forward write refused for room to hold reconcile_put", func() ([]scan.ReconcileHold, bool) {
		held := restarted.MarkStats().ReconcileHeld
		return held, slices.Contains(held, scan.ReconcileHold{Step: "reconcile_put"})
	})
	w.requireStanding(t, "while the forward write is refused", sid, 1)
	w.requireNoEndAnswer(t, "while the forward write is refused", sid, ownerEndKey(t, sid), 0)
	w.freeMarks(t, filler)
	rec := w.awaitEnded(t, sid, native.MarkEndCaseA, 1)
	if !sameMark(rec, end) {
		t.Errorf("once room freed the record is %+v, want the end written forward as its copy holds it, %+v", rec, end)
	}
	if answer := w.awaitEndAnswer(t, sid, ownerEndKey(t, sid)); !endedBy(answer, native.MarkEndCaseA, 1) {
		t.Errorf("the stored end is answered %+v, want ended (a) at N 1", answer)
	}
}

// Marks refused for room, then a restart: the refused create's copy, purged by its write-back, and
// the refused raise's, written back from the record, leave the restart's reconcile nothing to write
// back or forward once room frees, so neither refused mark stands, the raise's record holds none of
// its fields, and no view is set pending.
func TestARestartWritesNoRefusedMarkForward(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{MarksMaxBytes: 64 << 10})
	created, raised := w.sessionIn(t, "ses_refused_create", 0), w.sessionIn(t, "ses_refused_raise", 0)
	w.owned(t, created, ctxN(1), 1)
	w.owned(t, raised, ctxN(1), 1)
	a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
	awaitGate(t, a.Partition)
	if answer := w.markAnswered(t, raised, 1, 1); answer.Applied == nil {
		t.Fatalf("the first mark of %s is answered %+v, want applied", raised, answer)
	}
	applied := w.awaitRecord(t, raised, 1)
	filler := w.fillMarks(t)
	var last uint64
	for _, m := range []struct {
		sid string
		n   uint64
	}{{created, 1}, {raised, 2}} {
		id, p := w.mark(t, m.sid, 1, m.n)
		if answer := w.awaitAnswer(t, m.sid, id); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalFull {
			t.Fatalf("the mark of %s at N %d is answered %+v, want refused: full", m.sid, m.n, answer)
		}
		last = max(last, p)
	}
	w.awaitCheckpoint(t, 0, last)
	a.crash()
	w.freeMarks(t, filler)

	settled := make(chan string, 16)
	restarted, seam := w.startOwnerWith(t, "fanout-a", func(cfg *scan.Config) { cfg.MarksHooks.ReconcileSettled = settledInto(settled) })
	awaitSettled(t, settled, raised)
	time.Sleep(time.Second)
	if rec, _, ok := w.record(t, created); ok {
		t.Errorf("after the restart the refused create's record %+v stands, want none", rec)
	}
	if c, ok := w.copyOf(t, created); ok {
		t.Errorf("after the restart the refused create's copy is %+v, want none", c)
	}
	if v := restarted.MarkView(created); v != nil {
		t.Errorf("after the restart the refused create's view is %+v, want none", v)
	}
	if rec, _, ok := w.record(t, raised); !ok || !sameMark(rec, applied) || rec.Ended != nil {
		t.Errorf("after the restart the record of %s is %+v (found %t), want the mark of N 1 standing as applied, holding nothing of the refused raise", raised, rec, ok)
	}
	if c, ok := w.copyOf(t, raised); !ok || c.Record == nil || !sameMark(*c.Record, applied) || c.Pending != nil {
		t.Errorf("after the restart the copy of %s is %+v (found %t), want the applied record's copy, with no pending", raised, c, ok)
	}
	if v, ok := restarted.MarkView(raised).(protocol.Standing); !ok || !sameMark(v.Record, applied) {
		t.Errorf("after the restart the view of %s is %+v, want standing on the mark of N 1", raised, restarted.MarkView(raised))
	}
	for _, sid := range []string{created, raised} {
		requireNoSetPending(t, "after the restart", seam, sid, 0)
	}
}
