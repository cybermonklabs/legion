//go:build natslive

package scan_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A record fan-out deleted does not come back after a repair. envoy_fanout restored alone from a
// backup taken before the records of two ended marks were deleted, or recovered in place under a
// new identity that kept the deletes and lost their tombstones: the copy that holds a prior is
// written back to it, the one with none becomes a tombstone, and neither record is written forward,
// so both stay ended. envoy_session_marks repaired alone from a backup holding a record whose
// tombstone went after its keep: the record is deleted and no copy is written; beside it a record
// next to a key that holds pending alone is settled by its N. A record fan-out's own removal
// deleted after its end (a), envoy_session_marks repaired alone from a backup holding it standing
// while marks-identity is missing, a change of both stores: the tombstone that removal wrote, newer
// than the brought-back record, deletes it.
func TestADeletedRecordDoesNotComeBackAfterARepair(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// recover gives envoy_fanout its new identity once the records are deleted, from snap, the
		// backup taken before.
		recover func(t *testing.T, w *marksWorld, snap fanouttest.BucketSnapshot)
	}{
		{"envoy_fanout restored from before the deletes", func(t *testing.T, w *marksWorld, snap fanouttest.BucketSnapshot) {
			identity := id.New()
			fanouttest.RestoreBucket(t, w.ops, native.FanoutBucket, snap, 1, identity, "restore-fanout-"+identity)
		}},
		{"envoy_fanout recovered without the tombstones", func(t *testing.T, w *marksWorld, _ fanouttest.BucketSnapshot) {
			identity := id.New()
			fanouttest.Reidentify(t, w.ops, native.FanoutBucket, identity, "recover-fanout-"+identity)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startMarksWorld(t, fanouttest.Options{})
			withPrior, without := w.sessionIn(t, "ses_deleted_prior", 0), w.sessionIn(t, "ses_deleted_bare", 0)
			prior := native.MarkTombstone{
				Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: 1, Case: native.MarkEndCaseA, N: 3,
				DeletedAt: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC), Version: 4, Term: native.MarkTerm{Counter: 1, StreamID: "FANOUT-OTHER"},
			}
			created := standingRecord(w.notifications, 1, 1)
			created.BindingGeneration, created.Version = 2, 5
			w.putMarkRecord(t, withPrior, created)
			w.putCopy(t, withPrior, native.MarkCopy{Record: &created, Prior: &prior})
			w.listedRecord(t, without)
			snap := fanouttest.SnapshotBucket(t, w.ops, native.FanoutBucket)
			for _, sid := range []string{withPrior, without} {
				w.deleteKey(t, native.MarksBucket, native.MarkRecordKeyPrefix+sid)
			}
			row.recover(t, w, snap)

			p := w.startMarked(t, w.marksConfig("fanout-a", marksOn()))
			if c, ok := w.copyOf(t, withPrior); !ok || c.Record != nil || c.Tombstone == nil || *c.Tombstone != prior {
				t.Errorf("the copy that held a prior reads %+v (found %t), want written back to that prior %+v", c, ok, prior)
			}
			if c, ok := w.copyOf(t, without); !ok || c.Record != nil || c.Tombstone == nil {
				t.Errorf("the copy with no prior reads %+v (found %t), want a tombstone", c, ok)
			}
			for _, sid := range []string{withPrior, without} {
				if rec, _, ok := w.record(t, sid); ok {
					t.Errorf("the deleted record of %s came back: %+v", sid, rec)
				}
				if v, standing := p.MarkView(sid).(protocol.Standing); standing {
					t.Errorf("the view of %s stands on %+v, want its mark ended", sid, v)
				}
			}
		})
	}

	t.Run("a repaired record with neither copy nor tombstone", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		gone, pending := w.sessionIn(t, "ses_deleted_gone", 0), w.sessionIn(t, "ses_deleted_pending", 0)
		a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
		awaitGate(t, a.Partition)
		w.putMarkRecord(t, gone, standingRecord(w.notifications, 1, 1))
		m := writtenBack(w.notifications, 1)
		landed := deposedCreate(m)
		w.putMarkRecord(t, pending, landed)
		w.putCopy(t, pending, native.MarkCopy{Pending: &m, Version: 1, Term: native.MarkTerm{Counter: 1, StreamID: "FANOUT-OTHER"}})
		snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
		w.deleteKey(t, native.MarksBucket, native.MarkRecordKeyPrefix+gone)

		w.repairMarks(t, a.Partition, a.proxy, snap, fanouttest.RestoreMarksOptions{MarksAlone: true})
		if rec, _, ok := w.record(t, gone); ok {
			t.Errorf("the restored record with neither copy nor tombstone stands: %+v, want it deleted", rec)
		}
		if c, ok := w.copyOf(t, gone); ok {
			t.Errorf("the restored record with neither copy nor tombstone got the copy %+v, want none", c)
		}
		rec, _, ok := w.record(t, pending)
		if !ok || rec.N != landed.N || rec.Ended != nil {
			t.Errorf("the record beside the key holding pending reads %+v (found %t), want it standing at N %d", rec, ok, landed.N)
		}
		if c, ok := w.copyOf(t, pending); !ok || c.Pending != nil || c.Record == nil || c.Record.N != landed.N {
			t.Errorf("the key holding pending reads %+v (found %t), want the copy written from the record at its N %d", c, ok, landed.N)
		}
	})

	t.Run("fan-out's own delete, then a repair under a change of both stores", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_deleted_both", 0)
		w.owned(t, sid, ctxN(1), 1)
		a := w.activate(t, 0, w.removalsConfig("fanout-a"), 0)
		awaitGate(t, a.Partition)
		if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
			t.Fatalf("the mark is answered %+v, want applied", answer)
		}
		snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
		w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
		w.awaitEnded(t, sid, native.MarkEndCaseA, 1)
		testwait.Until(t, "fan-out's removal to delete the ended record", func() (bool, bool) {
			_, _, ok := w.record(t, sid)
			return ok, !ok
		})
		tomb, ok := w.copyOf(t, sid)
		if !ok || tomb.Tombstone == nil {
			t.Errorf("once fan-out deleted the record the copy reads %+v (found %t), want its tombstone", tomb, ok)
		}
		a.stop()
		fanouttest.RestoreMarks(t, w.ops, snap, fanouttest.RestoreMarksOptions{MarksAlone: true}).Lift()
		w.deleteKey(t, native.FanoutBucket, native.MarksIdentityKey)

		w.startMarked(t, w.removalsConfig("fanout-b"))
		if rec, _, ok := w.record(t, sid); ok {
			t.Errorf("after the repair under a change of both stores the deleted record came back: %+v", rec)
		}
		if c, ok := w.copyOf(t, sid); tomb.Tombstone != nil && (!ok || c.Tombstone == nil || *c.Tombstone != *tomb.Tombstone) {
			t.Errorf("after the repair the copy reads %+v (found %t), want the removal's tombstone %+v", c, ok, *tomb.Tombstone)
		}
	})
}
