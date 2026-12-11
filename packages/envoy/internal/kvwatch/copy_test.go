package kvwatch_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// copyRow is a watcher on the shared server's test bucket that never starts, whose complete-through
// revision a row sets itself (kvwatch.SetThrough) in its first revision space, and an empty copy of
// string values held to it.
func copyRow(t *testing.T) (*kvwatch.Watcher, *kvwatch.Copy[string]) {
	t.Helper()
	_, kv := bucket(t, testnats.URL(t))
	w := kvwatch.New("test cache", kv, newSeen())
	copied := kvwatch.NewCopy(kvwatch.Rows[string]{Decode: func(entry kvwatch.Entry) (string, bool, error) {
		return string(entry.Value), true, nil
	}})
	return w, &copied
}

// completedRead has copied complete a whole read at lastSeq with no record delivered.
func completedRead(copied *kvwatch.Copy[string], lastSeq uint64) {
	read := kvwatch.Read{LastSeq: lastSeq, StreamRead: 1}
	copied.BeginRead(read)
	copied.CompleteRead(read)
}

// deliver hands copied one record the watch delivered, failing the test on an error.
func deliver(t *testing.T, copied *kvwatch.Copy[string], entry kvwatch.Entry) {
	t.Helper()
	if err := copied.Delivered(entry); err != nil {
		t.Fatalf("deliver %+v: %v", entry, err)
	}
}

// forgottenKey is a copy that held K at 10, was delivered K's delete marker at 20, and, complete
// through 20, forgot K's fence (Copy.CleanupFences).
func forgottenKey(t *testing.T) (*kvwatch.Watcher, *kvwatch.Copy[string]) {
	t.Helper()
	w, copied := copyRow(t)
	completedRead(copied, 5)
	deliver(t, copied, kvwatch.Entry{Key: "K", Op: kvwatch.OpPut, Value: []byte("held"), Revision: 10})
	deliver(t, copied, kvwatch.Entry{Key: "K", Op: kvwatch.OpDelete, Revision: 20})
	kvwatch.SetThrough(w, 20)
	copied.CleanupFences(w)
	if fence := copied.FenceFor(w.Epoch(), "K"); fence != 0 || copied.FenceLen() != 0 {
		t.Fatalf("the copy complete through K's marker holds the fence %d for K and %d keys, want K forgotten", fence, copied.FenceLen())
	}
	return w, copied
}

// requireForgotten fails the test unless the copy holds no entry and no fence for K.
func requireForgotten(t *testing.T, copied *kvwatch.Copy[string], what string) {
	t.Helper()
	if value, held := copied.Get("K"); held || copied.FenceLen() != 0 {
		t.Fatalf("after %s the copy holds K = %q (%v) and %d fence keys, want nothing", what, value, held, copied.FenceLen())
	}
}

// A local Put of a forgotten key at or below the revision the copy is complete through stores
// nothing and sets no fence: the copy applied K's marker at 20, and a write-through of K at 15
// answered after the fence forgot K is older than that marker.
func TestAPutBelowTheCompleteThroughRevisionForAForgottenKeyStoresNothing(t *testing.T) {
	w, copied := forgottenKey(t)
	if outcome := copied.Put(w, w.Epoch(), "K", "delayed", 15); outcome != kvwatch.Fenced {
		t.Fatalf("the delayed Put of K at 15 came to outcome %d, want Fenced (%d)", outcome, kvwatch.Fenced)
	}
	requireForgotten(t, copied, "the delayed Put")
}

// A local Apply of a forgotten key's record at or below the revision the copy is complete through
// stores nothing: a read-through of K at 15 that answered after the fence forgot K.
func TestAnApplyBelowTheCompleteThroughRevisionForAForgottenKeyStoresNothing(t *testing.T) {
	w, copied := forgottenKey(t)
	outcome, err := copied.Apply(w, w.Epoch(), kvwatch.Entry{Key: "K", Op: kvwatch.OpPut, Value: []byte("delayed"), Revision: 15})
	if err != nil || outcome != kvwatch.Fenced {
		t.Fatalf("the delayed Apply of K at 15 came to outcome %d, %v; want Fenced (%d)", outcome, err, kvwatch.Fenced)
	}
	requireForgotten(t, copied, "the delayed Apply")
}

// A local Evict of a forgotten key at or below the revision the copy is complete through sets no
// fence: a delete of K at 15 whose own record the cache could not read back.
func TestAnEvictBelowTheCompleteThroughRevisionForAForgottenKeySetsNoFence(t *testing.T) {
	w, copied := forgottenKey(t)
	if outcome := copied.Evict(w, w.Epoch(), "K", 15); outcome != kvwatch.Fenced {
		t.Fatalf("the delayed Evict of K at 15 came to outcome %d, want Fenced (%d)", outcome, kvwatch.Fenced)
	}
	requireForgotten(t, copied, "the delayed Evict")
}

// The three tests above are the proofs other packages' rows of a copy's local results name
// (kvwatchtest.PutProof, ApplyProof, EvictProof), so each must stay a top-level test of this
// package under the name kvwatchtest holds: a rename here fails this test rather than leaving
// those rows naming a test that is gone.
func TestEveryProofARowOfACopysLocalResultsMayNameIsATestHere(t *testing.T) {
	kvwatchtest.RequireKVWatchProofs(t)
}

// A delivery of the watch is not held to the rule of a forgotten key: the watcher delivers what the
// bucket holds, so a record of K at 15 it delivers is taken.
func TestADeliveryOfTheWatchIsNotHeldToTheForgottenKeyRule(t *testing.T) {
	_, copied := forgottenKey(t)
	deliver(t, copied, kvwatch.Entry{Key: "K", Op: kvwatch.OpPut, Value: []byte("delivered"), Revision: 15})
	if value, held := copied.Get("K"); !held || value != "delivered" {
		t.Fatalf("after the watch delivered K at 15 the copy holds K = %q (%v), want the delivered value", value, held)
	}
}

// A local result for a forgotten key above the revision the copy is complete through is taken: it
// is a record the copy has not applied yet.
func TestAResultAboveTheCompleteThroughRevisionForAForgottenKeyIsTaken(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result func(*kvwatch.Watcher, *kvwatch.Copy[string]) kvwatch.Outcome
		value  string
	}{
		{name: "Put", value: "written", result: func(w *kvwatch.Watcher, copied *kvwatch.Copy[string]) kvwatch.Outcome {
			return copied.Put(w, w.Epoch(), "K", "written", 21)
		}},
		{name: "Apply", value: "read", result: func(w *kvwatch.Watcher, copied *kvwatch.Copy[string]) kvwatch.Outcome {
			outcome, _ := copied.Apply(w, w.Epoch(), kvwatch.Entry{Key: "K", Op: kvwatch.OpPut, Value: []byte("read"), Revision: 21})
			return outcome
		}},
		{name: "Evict", result: func(w *kvwatch.Watcher, copied *kvwatch.Copy[string]) kvwatch.Outcome {
			return copied.Evict(w, w.Epoch(), "K", 21)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, copied := forgottenKey(t)
			if outcome := tc.result(w, copied); outcome != kvwatch.Applied {
				t.Fatalf("the %s of K at 21 came to outcome %d, want Applied (%d)", tc.name, outcome, kvwatch.Applied)
			}
			value, held := copied.Get("K")
			if held != (tc.value != "") || value != tc.value || copied.FenceFor(w.Epoch(), "K") != 21 {
				t.Fatalf("after the %s of K at 21 the copy holds K = %q (%v) at the fence %d, want %q at 21",
					tc.name, value, held, copied.FenceFor(w.Epoch(), "K"), tc.value)
			}
		})
	}
}

// The rule of a forgotten key resets with the revision space: a write of K at revision 1 after K's
// marker is refused in the space the copy was complete through K's marker in, and taken in the
// space of the bucket created again, whose revisions number from 1.
func TestTheForgottenKeyRuleResetsWithTheEpoch(t *testing.T) {
	r := newResumeRig(t, []string{"K", "other"}, nil)
	marker := r.del(t, "K")
	eventually(t, "the copy to forget K's fence once complete through its marker", func() bool {
		through, _, _ := kvwatch.Through(r.w)
		return through == marker && r.cache.fenceFor(r.w.Epoch(), "K") == 0
	})
	old := r.w.Epoch()
	if outcome := r.cache.put(r.w, old, "K", "late", 1); outcome != kvwatch.Fenced {
		t.Fatalf("a write of K at 1 in the space it was forgotten in came to outcome %d, want Fenced (%d)", outcome, kvwatch.Fenced)
	}
	recreate(t, r.admin, "other")
	r.outage(0)
	r.rewatch(t)
	epoch := r.w.Epoch()
	if epoch == old {
		t.Fatalf("the rewatch onto the recreated bucket left the watcher at epoch %d", epoch)
	}
	if outcome := r.cache.put(r.w, old, "K", "old space", 2); outcome != kvwatch.Dropped {
		t.Fatalf("a write of K through a handle of the old space came to outcome %d, want Dropped (%d)", outcome, kvwatch.Dropped)
	}
	if outcome := r.cache.put(r.w, epoch, "K", "new space", 2); outcome != kvwatch.Applied {
		t.Fatalf("a write of K at 2 in the new space came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
	}
	if value, _ := r.cache.value("K"); value != "new space" {
		t.Fatalf("after the new space's write the copy holds K = %q, want %q", value, "new space")
	}
}

// A marker delivered after a newer local Put forgets nothing: a local Put of K at 11 lands, then the
// watch delivers K's marker at 10. The fence refuses the marker, so the entry, its fence and the
// fence's size stay, and the copy complete through 11 forgets nothing of K, which it holds.
func TestAMarkerDeliveredAfterANewerLocalPutForgetsNothing(t *testing.T) {
	w, copied := copyRow(t)
	completedRead(copied, 5)
	deliver(t, copied, kvwatch.Entry{Key: "K", Op: kvwatch.OpPut, Value: []byte("held"), Revision: 8})
	kvwatch.SetThrough(w, 9)
	if outcome := copied.Put(w, w.Epoch(), "K", "local", 11); outcome != kvwatch.Applied {
		t.Fatalf("the local Put of K at 11 came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
	}
	fences := copied.FenceLen()
	deliver(t, copied, kvwatch.Entry{Key: "K", Op: kvwatch.OpDelete, Revision: 10})
	kvwatch.SetThrough(w, 11)
	copied.CleanupFences(w)
	if value, held := copied.Get("K"); !held || value != "local" || copied.FenceFor(w.Epoch(), "K") != 11 || copied.FenceLen() != fences {
		t.Fatalf("after the marker at 10 the copy holds K = %q (%v) at the fence %d with %d keys, want %q at 11 with %d keys",
			value, held, copied.FenceFor(w.Epoch(), "K"), copied.FenceLen(), "local", fences)
	}
}

// A whole read's completion keeps a local delete fence above its snapshot: the read's stream read
// found S = 30, a local Evict of K at D = 40 lands during the read, and the read completes, the copy
// complete through 30. A delayed local Put of K at 35, between S and D, is refused and K stays
// absent; the fence stays at 40 until ordered delivery reaches 40, the delete's own marker, and then
// the copy forgets it.
func TestAFullReadKeepsALocalDeleteFenceAboveItsLastSequence(t *testing.T) {
	w, copied := copyRow(t)
	read := kvwatch.Read{LastSeq: 30, StreamRead: 1}
	copied.BeginRead(read)
	deliver(t, copied, kvwatch.Entry{Key: "K", Op: kvwatch.OpPut, Value: []byte("scanned"), Revision: 20})
	if outcome := copied.Evict(w, w.Epoch(), "K", 40); outcome != kvwatch.Applied {
		t.Fatalf("the local Evict of K at 40 came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
	}
	copied.CompleteRead(read)
	kvwatch.SetThrough(w, 30)
	copied.CleanupFences(w)
	if fence := copied.FenceFor(w.Epoch(), "K"); fence != 40 {
		t.Fatalf("after the read completed at 30 the fence holds %d for K, want the local delete's 40", fence)
	}
	if outcome := copied.Put(w, w.Epoch(), "K", "delayed", 35); outcome != kvwatch.Fenced {
		t.Fatalf("the delayed Put of K at 35 came to outcome %d, want Fenced (%d)", outcome, kvwatch.Fenced)
	}
	if value, held := copied.Get("K"); held {
		t.Fatalf("the delayed Put of K at 35 restored K = %q", value)
	}
	deliver(t, copied, kvwatch.Entry{Key: "K", Op: kvwatch.OpDelete, Revision: 40})
	kvwatch.SetThrough(w, 40)
	copied.CleanupFences(w)
	if fence := copied.FenceFor(w.Epoch(), "K"); fence != 0 || copied.FenceLen() != 0 {
		t.Fatalf("once ordered delivery reached 40 the fence holds %d for K and %d keys, want it forgotten", fence, copied.FenceLen())
	}
}

// A marker a whole read's scan delivers above the read's snapshot is forgotten at ordered progress:
// the scan delivers X's marker at 35, past the stream read's 30, and the completion keeps its fence,
// which refuses a delayed Put of X at 33; once ordered delivery reaches 36, through another key, the
// unchanged fence of the absent key is forgotten.
func TestAScanMarkerAboveTheSnapshotIsForgottenAtOrderedProgress(t *testing.T) {
	w, copied := copyRow(t)
	read := kvwatch.Read{LastSeq: 30, StreamRead: 1}
	copied.BeginRead(read)
	deliver(t, copied, kvwatch.Entry{Key: "Y", Op: kvwatch.OpPut, Value: []byte("y"), Revision: 12})
	deliver(t, copied, kvwatch.Entry{Key: "X", Op: kvwatch.OpDelete, Revision: 35})
	copied.CompleteRead(read)
	kvwatch.SetThrough(w, 30)
	copied.CleanupFences(w)
	if fence := copied.FenceFor(w.Epoch(), "X"); fence != 35 {
		t.Fatalf("after the read completed at 30 the fence holds %d for X, want its marker's 35", fence)
	}
	if outcome := copied.Put(w, w.Epoch(), "X", "delayed", 33); outcome != kvwatch.Fenced {
		t.Fatalf("the delayed Put of X at 33 came to outcome %d, want Fenced (%d)", outcome, kvwatch.Fenced)
	}
	deliver(t, copied, kvwatch.Entry{Key: "Y", Op: kvwatch.OpPut, Value: []byte("y2"), Revision: 36})
	kvwatch.SetThrough(w, 36)
	copied.CleanupFences(w)
	if fence := copied.FenceFor(w.Epoch(), "X"); fence != 0 || copied.FenceLen() != 1 {
		t.Fatalf("once ordered delivery reached 36 the fence holds %d for X and %d keys, want X forgotten and Y kept", fence, copied.FenceLen())
	}
}
