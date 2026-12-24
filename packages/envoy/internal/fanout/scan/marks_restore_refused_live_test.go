//go:build natslive

package scan_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// refusedRestore runs a partition of w whose store holds sid's next write-back, marks sid at n of
// binding over a full envoy_session_marks, backs envoy_fanout up while the refused mark's copy
// waits for its write-back, then lets the write-back go and waits for the refusal's answer; after
// runs then. It frees the room, stops the partition, as a crash does, and restores envoy_fanout
// alone from the backup under a new identity.
func (w *marksWorld) refusedRestore(t *testing.T, sid string, binding, n uint64, after func()) {
	t.Helper()
	hooks := fanouttest.NewMarkHooks()
	mc := marksOn()
	mc.StoreHooks = hooks.Hooks()
	a := w.activate(t, 0, w.marksConfig("fanout-a", mc), 0)
	awaitGate(t, a.Partition)
	filler := w.fillMarks(t)
	held := hooks.HoldBeforeWriteBack(sid)
	pub, _ := w.mark(t, sid, binding, n)
	testwait.Receive(t, "the refused mark's write-back to reach its hold", held.Held())
	snap := fanouttest.SnapshotBucket(t, w.ops, native.FanoutBucket)
	held.Release()
	if answer := w.awaitAnswer(t, sid, pub); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalFull {
		t.Fatalf("the mark over a full %s is answered %+v, want refused: full", native.MarksBucket, answer)
	}
	after()
	w.freeMarks(t, filler)
	a.crash()
	identity := id.New()
	fanouttest.RestoreBucket(t, w.ops, native.FanoutBucket, snap, 1, identity, "restore-fanout-"+identity)
}

// envoy_fanout restored alone from a backup taken between a refused mark's copy and its write-back
// writes nothing forward: a refused create's restored copy goes back to its prior, so the owner's
// republish of that N under a new publication id is answered ended while its end (a) of it stands,
// and a late mark of the older binding is answered ended by that prior; and a refused raise's
// restored copy is written back from the record, so the raise never lands.
func TestAnEnvoyFanoutRestoreWritesARefusedCreateBack(t *testing.T) {
	t.Parallel()
	t.Run("a refused create", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{MarksMaxBytes: 64 << 10})
		sid := w.sessionIn(t, "ses_refused_create", 0)
		w.owned(t, sid, ctxN(1), 2)
		prior := native.MarkTombstone{
			Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: 1, Case: native.MarkEndCaseA, N: 3,
			DeletedAt: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC), Version: 4, Term: native.MarkTerm{Counter: 1, StreamID: "FANOUT1"},
		}
		w.putCopy(t, sid, native.MarkCopy{Tombstone: &prior})
		w.refusedRestore(t, sid, 2, 1, func() { w.putOwnerEnd(t, sid, native.MarkEndCaseA, 2, 1) })

		w.startMarked(t, w.marksConfig("fanout-b", marksOn()))
		if c, ok := w.copyOf(t, sid); !ok || c.Record != nil || c.Tombstone == nil || *c.Tombstone != prior {
			t.Fatalf("after the restore the copy holds %+v (found %t), want the refused create written back to its prior %+v", c, ok, prior)
		}
		if rec, _, ok := w.record(t, sid); ok {
			t.Fatalf("after the restore the refused create's record %+v stands, want none written forward", rec)
		}
		again, _ := w.mark(t, sid, 2, 1)
		if answer := w.awaitAnswer(t, sid, again); answer.Ended == nil || answer.Ended.Case != native.MarkEndCaseA || answer.Ended.N != 1 {
			t.Errorf("the republished create is answered %+v, want ended by its end (a) at N 1", answer)
		}
		late, _ := w.mark(t, sid, 1, 2)
		if answer := w.awaitAnswer(t, sid, late); answer.Ended == nil || answer.Ended.Case != native.MarkEndCaseA || answer.Ended.N != 3 {
			t.Errorf("the older binding's late mark is answered %+v, want ended by the prior's (a) at N 3", answer)
		}
	})

	t.Run("a refused raise", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{MarksMaxBytes: 64 << 10})
		sid := w.sessionIn(t, "ses_refused_raise", 0)
		w.owned(t, sid, ctxN(1), 1)
		rec := w.listedRecord(t, sid)
		w.refusedRestore(t, sid, 1, 2, func() {})

		w.startMarked(t, w.marksConfig("fanout-b", marksOn()))
		if c, ok := w.copyOf(t, sid); !ok || c.Record == nil || c.Record.N != rec.N || c.Record.Version != rec.Version || c.Pending != nil {
			t.Errorf("after the restore the copy holds %+v (found %t), want it written back from the record at N %d", c, ok, rec.N)
		}
		time.Sleep(time.Second)
		if got, _, ok := w.record(t, sid); !ok || got.N != rec.N || got.Version != rec.Version {
			t.Errorf("after the restore the record reads %+v (found %t), want it as it stood at N %d: the raise never lands", got, ok, rec.N)
		}
	})
}
