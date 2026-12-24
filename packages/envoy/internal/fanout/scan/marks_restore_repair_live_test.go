//go:build natslive

package scan_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A repair of envoy_session_marks loses no applied mark: the reconcile under its new identity writes
// forward each record the repair lost from its copy, in the state the copy holds. From a backup
// taken before one mark applied and three others ended, by their owner's end (b), by the session's
// own retirement (c) and by an operator's end (b), the first stands again and the others read ended
// (b), (c) and (b) at their own N; and from the empty path, every record comes back from its copy,
// standing or ended, with the restore wake stored before marks-reconciled names the new identity.
// envoy_fanout restored alone from an older backup, lacking one standing record's copy, holding
// an older copy of another and the tombstone of a session whose record a later create wrote after
// that tombstone's keep: every copy is rewritten from its record and no record is deleted. Both
// buckets recovered, losing one mark's record delete and its tombstone and another's record create
// while its copy stands: the first record stands until its owner's end is put again, the second is
// written forward standing, and no tombstone is written.
func TestARepairLosesNoAppliedMark(t *testing.T) {
	t.Parallel()
	t.Run("from a backup before the ends", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		applied, byOwner, byOwn, byOperator := w.sessionIn(t, "ses_repair_applied", 0), w.sessionIn(t, "ses_repair_b", 0), w.sessionIn(t, "ses_repair_c", 0), w.sessionIn(t, "ses_repair_op", 0)
		w.owned(t, applied, ctxN(1), 1)
		w.owned(t, byOwner, ctxN(1), 1)
		own := w.owned(t, byOwn, ctxN(1), 1)
		w.owned(t, byOperator, ctxN(1), 1)
		a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
		awaitGate(t, a.Partition)
		for _, sid := range []string{byOwner, byOwn, byOperator} {
			if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
				t.Fatalf("the mark of %s is answered %+v, want applied", sid, answer)
			}
		}
		snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)

		if answer := w.markAnswered(t, applied, 1, 1); answer.Applied == nil {
			t.Fatalf("the mark after the backup is answered %+v, want applied", answer)
		}
		w.putOwnerEnd(t, byOwner, native.MarkEndCaseB, 1, 1)
		w.awaitEnded(t, byOwner, native.MarkEndCaseB, 1)
		own.Retire()
		w.awaitEnded(t, byOwn, native.MarkEndCaseC, 1)
		w.putOpEnd(t, byOperator, 1, 2)
		w.awaitEnded(t, byOperator, native.MarkEndCaseB, 2)

		w.repairMarks(t, a.Partition, a.proxy, snap, fanouttest.RestoreMarksOptions{MarksAlone: true})
		if rec, _, ok := w.record(t, applied); !ok || rec.Ended != nil || rec.N != 1 {
			t.Errorf("after the repair the mark applied after the backup reads %+v (found %t), want it standing at N 1", rec, ok)
		}
		for _, want := range []struct {
			sid, endCase string
			n            uint64
		}{{byOwner, native.MarkEndCaseB, 1}, {byOwn, native.MarkEndCaseC, 1}, {byOperator, native.MarkEndCaseB, 2}} {
			if rec, _, ok := w.record(t, want.sid); !ok || rec.Ended == nil || rec.Ended.Case != want.endCase || rec.Ended.N != want.n || rec.N != 1 {
				t.Errorf("after the repair %s reads %+v (found %t), want ended (%s) at N %d, as before the repair", want.sid, rec, ok, want.endCase, want.n)
			}
		}
	})

	t.Run("the empty path", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		standing, ended := w.sessionIn(t, "ses_empty_standing", 0), w.sessionIn(t, "ses_empty_ended", 0)
		w.owned(t, standing, ctxN(1), 1)
		w.owned(t, ended, ctxN(1), 1)
		a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
		awaitGate(t, a.Partition)
		for _, sid := range []string{standing, ended} {
			if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
				t.Fatalf("the mark of %s is answered %+v, want applied", sid, answer)
			}
		}
		w.putOwnerEnd(t, ended, native.MarkEndCaseA, 1, 1)
		w.awaitEnded(t, ended, native.MarkEndCaseA, 1)
		snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)

		marks := w.repairMarks(t, a.Partition, a.proxy, snap, fanouttest.RestoreMarksOptions{MarksAlone: true, SnapshotHoldStart: time.Now().Add(-fanouttest.MarksRepairBackupAge - time.Hour)})
		if rec, _, ok := w.record(t, standing); !ok || rec.Ended != nil || rec.N != 1 {
			t.Errorf("after the empty repair the standing mark reads %+v (found %t), want it written forward standing", rec, ok)
		}
		if rec, _, ok := w.record(t, ended); !ok || rec.Ended == nil || rec.Ended.Case != native.MarkEndCaseA || rec.Ended.N != 1 {
			t.Errorf("after the empty repair the ended mark reads %+v (found %t), want it written forward ended (a) at N 1", rec, ok)
		}
		wake, ok := w.restoreWakeAt(t, marks)
		reconciled, found := w.fanoutKeyAt(t, native.MarksReconciledKey)
		switch {
		case !ok:
			t.Errorf("the owner's lane holds no restore wake naming envoy_session_marks' new identity %s", marks)
		case !found || !wake.Before(reconciled.Time):
			t.Errorf("the restore wake is stored at %s, want before marks-reconciled's write at %s (found %t)", wake, reconciled.Time, found)
		}
	})

	t.Run("envoy_fanout alone from an older backup", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		missing, older, recreated := w.sessionIn(t, "ses_cr11_missing", 0), w.sessionIn(t, "ses_cr11_older", 0), w.sessionIn(t, "ses_cr11_recreated", 0)
		first := standingRecord(w.notifications, 1, 1)
		w.putMarkRecord(t, missing, first)
		w.listedRecord(t, older)
		removed := native.MarkTombstone{
			Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: 1, Case: native.MarkEndCaseA, N: 3,
			DeletedAt: time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC), Version: 4, Term: native.MarkTerm{Counter: 1, StreamID: "FANOUT-OTHER"},
		}
		w.putCopy(t, recreated, native.MarkCopy{Tombstone: &removed})
		snap := fanouttest.SnapshotBucket(t, w.ops, native.FanoutBucket)

		w.putCopy(t, missing, native.MarkCopy{Record: &first})
		raised := standingRecord(w.notifications, 2, 2)
		raised.Version = 2
		w.putMarkRecord(t, older, raised)
		w.putCopy(t, older, native.MarkCopy{Record: &raised})
		w.deleteKey(t, native.FanoutBucket, native.MarkCopyKeyPrefix+recreated)
		later := standingRecord(w.notifications, 1, 3)
		later.BindingGeneration = 2
		w.putMarkRecord(t, recreated, later)
		w.putCopy(t, recreated, native.MarkCopy{Record: &later})
		identity := id.New()
		fanouttest.RestoreBucket(t, w.ops, native.FanoutBucket, snap, 1, identity, "restore-fanout-"+identity)

		w.startMarked(t, w.marksConfig("fanout-a", marksOn()))
		for _, want := range []struct {
			sid string
			rec native.MarkRecord
		}{{missing, first}, {older, raised}, {recreated, later}} {
			if rec, _, ok := w.record(t, want.sid); !ok || rec.N != want.rec.N || rec.Version != want.rec.Version || rec.Ended != nil {
				t.Errorf("after the restore the record of %s reads %+v (found %t), want it standing as it was at N %d", want.sid, rec, ok, want.rec.N)
			}
			if c, ok := w.copyOf(t, want.sid); !ok || c.Tombstone != nil || c.Record == nil || c.Record.N != want.rec.N || c.Record.Version != want.rec.Version {
				t.Errorf("after the restore the copy of %s reads %+v (found %t), want it rewritten from its record at N %d", want.sid, c, ok, want.rec.N)
			}
		}
	})

	t.Run("both buckets recovered", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		back, lost := w.sessionIn(t, "ses_cr14_back", 0), w.sessionIn(t, "ses_cr14_lost", 0)
		w.owned(t, back, ctxN(1), 1)
		w.owned(t, lost, ctxN(1), 1)
		w.listedRecord(t, back)
		kept := standingRecord(w.notifications, 1, 2)
		w.putCopy(t, lost, native.MarkCopy{Record: &kept})
		for _, bucket := range []string{native.MarksBucket, native.FanoutBucket} {
			identity := id.New()
			fanouttest.Reidentify(t, w.ops, bucket, identity, "recover-"+identity)
		}

		w.startMarked(t, w.marksConfig("fanout-a", marksOn()))
		if rec, _, ok := w.record(t, lost); !ok || rec.Ended != nil || rec.N != kept.N {
			t.Errorf("after the recovery the mark whose record was lost reads %+v (found %t), want it written forward standing", rec, ok)
		}
		for _, sid := range []string{back, lost} {
			if c, ok := w.copyOf(t, sid); !ok || c.Tombstone != nil || c.Record == nil {
				t.Errorf("after the recovery the copy of %s reads %+v (found %t), want its record's copy and no tombstone", sid, c, ok)
			}
		}
		if rec, _, ok := w.record(t, back); !ok || rec.Ended != nil {
			t.Fatalf("after the recovery the mark whose delete was lost reads %+v (found %t), want it back standing", rec, ok)
		}
		w.putOwnerEnd(t, back, native.MarkEndCaseA, 1, 1)
		w.awaitEnded(t, back, native.MarkEndCaseA, 1)
	})
}
