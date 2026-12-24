//go:build natslive

package scan_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// olderTombstone is the tombstone of the rig's owner's mark of N n at binding, ended (a), at
// version, as an earlier owner's delete left it, deleted now.
func olderTombstone(binding, n, version uint64) native.MarkTombstone {
	return native.MarkTombstone{
		Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: binding, Case: native.MarkEndCaseA, N: n,
		DeletedAt: time.Now(), Version: version, Term: earlierTerm,
	}
}

// requireNoRestoreWake fails the test where the owner's lane holds a restore wake.
func (w *marksWorld) requireNoRestoreWake(t *testing.T, what string) {
	t.Helper()
	for _, m := range w.lane(t) {
		if m.msg.MarksRestored != nil {
			t.Errorf("%s: the owner's lane holds the restore wake %+v, want none", what, *m.msg.MarksRestored)
		}
	}
}

// markAnswers is every answer on the owner's lane to a mark of sid.
func (w *marksWorld) markAnswers(t *testing.T, sid string) []native.MarkAnswer {
	t.Helper()
	var out []native.MarkAnswer
	for _, m := range w.lane(t) {
		if a := m.msg.MarkAnswer; a != nil && a.Session == sid {
			out = append(out, *a)
		}
	}
	return out
}

// A crash between a create's copy and its record, then a restart: the copy, of the crashed
// process's term and newer than the absent record, is written back to its prior tombstone holding
// the create as pending, and the view set pending; the owner's retry of that N writes the record and
// is the mark's one answer, and no restore wake is stored (CR1). After a new identity of
// envoy_session_marks the same copy is taken as applied and lost and written forward (CR15). With
// part (2) bound as the service binds it, the crashed owner's checkpoint stays below the mark, so
// after the restart's write-back the replay at P writes the record and is the mark's one answer.
func TestACrashBetweenCopyAndRecordReplaysTheMark(t *testing.T) {
	t.Parallel()

	t.Run("a restart", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_crash_copy", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		older := olderTombstone(1, 1, 2)
		w.putCopy(t, sid, native.MarkCopy{Tombstone: &older})
		late, _ := w.crashedOne(t, "fanout-a", c, 1, 2)
		restarted, seam := w.startOwner(t, "fanout-a", 0)
		awaitWrittenBack(t, restarted.Partition, sid, 2)
		if got, ok := w.copyOf(t, sid); !ok || got.Tombstone == nil || !sameTombstone(*got.Tombstone, older) || got.Record != nil || got.Pending == nil || got.Pending.N != 2 {
			t.Errorf("after the restart the copy is %+v (found %t), want the prior tombstone holding the create of N 2 as pending", got, ok)
		}
		requireCallWithin(t, "the restart's write-back", seam, scan.PendingCall{Sid: sid, Pos: positionOf(late.Source)}, 2*time.Second)
		id, _ := w.mark(t, sid, 1, 2)
		if answer := w.awaitAnswer(t, sid, id); answer.Applied == nil {
			t.Fatalf("the owner's retry of N 2 is answered %+v, want applied", answer)
		}
		rec := w.awaitRecord(t, sid, 2)
		if rec.PublicationID == late.PublicationID && rec.Term == late.Term {
			t.Errorf("the record is %+v, want the retry's write, not the crashed put's", rec)
		}
		requireCallWithin(t, "the owner's retry", seam, scan.PendingCall{Sid: sid, End: true}, 5*time.Second)
		time.Sleep(time.Second)
		if answers := w.markAnswers(t, sid); len(answers) != 1 {
			t.Errorf("the owner's lane holds %d answers to marks of %s, want the retry's alone: %+v", len(answers), sid, answers)
		}
		w.requireNoRestoreWake(t, "a restart")
	})

	t.Run("after a new identity of envoy_session_marks", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_crash_copy_repaired", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		older := olderTombstone(1, 1, 2)
		w.putCopy(t, sid, native.MarkCopy{Tombstone: &older})
		late, _ := w.crashedOne(t, "fanout-a", c, 1, 2)
		snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
		fanouttest.RestoreMarks(t, w.ops, snap, fanouttest.RestoreMarksOptions{MarksAlone: true}).Lift()
		repaired := w.streamIdentity(t, "KV_"+native.MarksBucket)
		restarted, seam := w.startOwner(t, "fanout-a", 0)
		w.awaitReconciled(t, restarted.Partition, repaired)
		rec := testwait.Until(t, "the crashed create written forward", func() (native.MarkRecord, bool) {
			rec, _, ok := w.record(t, sid)
			return rec, ok
		})
		if !sameMark(rec, late) || rec.Ended != nil {
			t.Errorf("after the repair the record is %+v, want the crashed create of N 2 written forward as its copy holds it", rec)
		}
		if got, ok := w.copyOf(t, sid); !ok || got.Record == nil || !sameMark(*got.Record, late) || got.Pending != nil {
			t.Errorf("after the repair the copy is %+v (found %t), want the forward-written record's copy", got, ok)
		}
		requireNoSetPending(t, "a forward write after a repair", seam, sid, 0)
	})

	t.Run("the replay at P, part (2) bound as the service binds it", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_crash_copy_replayed", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		older := olderTombstone(1, 1, 2)
		w.putCopy(t, sid, native.MarkCopy{Tombstone: &older})
		id, at := w.crashedHeldBelow(t, "fanout-a", c, 1, 2)
		_, replay := w.restartHoldingReplay(t, "fanout-a", sid)
		if got, ok := w.copyOf(t, sid); !ok || got.Tombstone == nil || !sameTombstone(*got.Tombstone, older) || got.Record != nil || got.Pending == nil || got.Pending.N != 2 {
			t.Fatalf("once the restart's reconcile settled the session the copy is %+v (found %t), want the prior tombstone holding the create of N 2 as pending", got, ok)
		}
		replay()
		w.requireReplayed(t, sid, id, 2, at)
		w.requireNoRestoreWake(t, "the replay at P")
	})
}

// A create over an older tombstone whose record write is refused for room, with a crash before its
// write-back, then a restart: the reconcile writes the copy back to the older tombstone at its own
// version, holding the create as pending, so no tombstone stands for the refused create; the
// create's replay, held until then, and the owner's retry are each refused for room again, and a
// late mark of the older binding is answered ended by the older tombstone.
func TestACrashedCreateWritesItsPriorBack(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{MarksMaxBytes: 64 << 10})
	sid := w.sessionIn(t, "ses_crashed_create", 0)
	c := w.owned(t, sid, ctxN(1), 2)
	older := olderTombstone(1, 3, 4)
	w.putCopy(t, sid, native.MarkCopy{Tombstone: &older})
	hooks := fanouttest.NewMarkHooks()
	back := hooks.HoldBeforeWriteBack(sid)
	marksCfg := marksOn()
	marksCfg.StoreHooks = hooks.Hooks()
	crashing := w.activate(t, 0, w.marksConfig("fanout-a", marksCfg), 0)
	awaitGate(t, crashing.Partition)
	w.awaitRegistered(t, c)
	w.fillMarks(t)
	first, _ := w.mark(t, sid, 2, 1)
	testwait.Receive(t, "the refused create's write-back to be held", back.Held())
	if got, ok := w.copyOf(t, sid); !ok || got.Record == nil || got.Record.BindingGeneration != 2 || got.Prior == nil || !sameTombstone(*got.Prior, older) {
		t.Fatalf("before the write-back the copy is %+v (found %t), want the create of binding 2 with the older tombstone as its prior", got, ok)
	}
	crashing.conn.Close()
	back.Release()
	crashing.stop()
	if got, ok := w.copyOf(t, sid); !ok || got.Record == nil {
		t.Fatalf("after the crash the copy is %+v (found %t), want the refused create's copy as the crash left it", got, ok)
	}

	replay := newSeamHold(t)
	restarted, _ := w.startOwnerWith(t, "fanout-a", func(cfg *scan.Config) {
		cfg.MarksHooks.BeforeMarkDecision = func(s string) {
			if s == sid {
				replay.wait()
			}
		}
	})
	awaitWrittenBack(t, restarted.Partition, sid, 1)
	if got, ok := w.copyOf(t, sid); !ok || got.Tombstone == nil || !sameTombstone(*got.Tombstone, older) || got.Record != nil || got.Pending == nil || got.Pending.BindingGeneration != 2 {
		t.Errorf("after the restart the copy is %+v (found %t), want the older tombstone at its own version holding the create as pending", got, ok)
	}
	replay.Release()
	for _, id := range []string{first, ""} {
		if id == "" {
			id, _ = w.mark(t, sid, 2, 1)
		}
		if answer := w.awaitAnswer(t, sid, id); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalFull {
			t.Errorf("the create of binding 2 at N 1 (%s) is answered %+v, want refused: full", id, answer)
		}
	}
	if rec, _, ok := w.record(t, sid); ok {
		t.Errorf("after the retry the record is %+v, want none", rec)
	}
	if got, ok := w.copyOf(t, sid); !ok || got.Tombstone == nil || !sameTombstone(*got.Tombstone, older) || got.Record != nil {
		t.Errorf("after the retry the copy is %+v (found %t), want the older tombstone at its own version", got, ok)
	}
	late, _ := w.mark(t, sid, 1, 2)
	if answer := w.awaitAnswer(t, sid, late); answer.Ended == nil || answer.Ended.Case != native.MarkEndCaseA || answer.Ended.N != 3 {
		t.Errorf("the late mark of the older binding is answered %+v, want ended by the older tombstone's (a) at N 3", answer)
	}
}
