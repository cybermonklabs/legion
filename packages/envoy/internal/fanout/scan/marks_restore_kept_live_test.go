//go:build natslive

package scan_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A repair of envoy_session_marks while the owner keeps its one connection: well within
// bucketCheckEvery, a minute (the test allows 20 s), the owner reads the new identity and its
// reconcile runs under it, and a record fan-out had deleted, which the repair's backup holds
// standing, is deleted again beside its tombstone instead of coming back standing.
func TestARepairUnderAKeptConnectionShutsTheGate(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_kept_deleted", 0)
	rec := w.listedRecord(t, sid)
	a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
	awaitGate(t, a.Partition)
	snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
	tombstone := native.MarkTombstone{
		Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: rec.BindingGeneration, Case: native.MarkEndCaseA, N: rec.N,
		DeletedAt: time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC), Version: rec.Version + 2, Term: native.MarkTerm{Counter: 1, StreamID: "FANOUT-OTHER"},
	}
	w.putCopy(t, sid, native.MarkCopy{Tombstone: &tombstone})
	w.deleteKey(t, native.MarksBucket, native.MarkRecordKeyPrefix+sid)

	repaired := time.Now()
	fanouttest.RestoreMarks(t, w.ops, snap, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{a.proxy}, MarksAlone: true}).Lift()
	marks := w.streamIdentity(t, "KV_"+native.MarksBucket)
	if _, _, ok := w.record(t, sid); !ok {
		t.Fatalf("the repair's backup brought back no record of %s", sid)
	}
	for {
		if m, ok := w.reconciled(t); ok && m.MarksStreamID == marks {
			break
		}
		if took := time.Since(repaired); took > 20*time.Second {
			t.Fatalf("%s after the repair marks-reconciled does not name the new identity %s: the owner has not reconciled under it", took, marks)
		}
		time.Sleep(100 * time.Millisecond)
	}
	awaitGate(t, a.Partition)
	if got, _, ok := w.record(t, sid); ok {
		t.Errorf("after the reconcile the deleted record stands again: %+v", got)
	}
	if c, ok := w.copyOf(t, sid); !ok || c.Tombstone == nil || c.Record != nil {
		t.Errorf("after the reconcile the copy reads %+v (found %t), want the tombstone", c, ok)
	}
}
