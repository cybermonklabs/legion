package leasetest_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const testBucket = rolelease.LeaseBucket

func apply(t *testing.T, b *leasetest.Bucket, kinds []rolelease.WriteKind, ops ...rolelease.KeyOp) (rolelease.Applied, error) {
	t.Helper()
	return b.Apply(t.Context(), rolelease.NewBatch(testBucket, kinds, ops...))
}

func mustGet(t *testing.T, b *leasetest.Bucket, key string) rolelease.Entry {
	t.Helper()
	entry, err := b.Get(t.Context(), key)
	if err != nil {
		t.Fatalf("Get(%s): %v", key, err)
	}
	return entry
}

func TestAWriteOnAStaleRevisionFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := leasetest.NewBucket(testBucket, nil)
		claim := []rolelease.WriteKind{rolelease.WriteClaim}
		applied, err := apply(t, b, claim, rolelease.CreateOp("lease.1.reviewer", []byte("a")))
		if err != nil || len(applied.Revisions) != 1 || applied.Revisions[0] != 1 {
			t.Fatalf("the create answered %+v, %v", applied, err)
		}
		if _, err := apply(t, b, claim, rolelease.CreateOp("lease.1.reviewer", []byte("b"))); !errors.Is(err, rolelease.ErrConditionFailed) {
			t.Errorf("a create of a key that holds a value answered %v", err)
		}
		if _, err := apply(t, b, claim, rolelease.UpdateOp("lease.1.reviewer", []byte("b"), 1)); err != nil {
			t.Fatalf("an update at the revision read failed: %v", err)
		}
		if _, err := apply(t, b, claim, rolelease.UpdateOp("lease.1.reviewer", []byte("c"), 1)); !errors.Is(err, rolelease.ErrConditionFailed) {
			t.Errorf("an update at a stale revision answered %v", err)
		}
		if _, err := apply(t, b, claim, rolelease.DeleteOp("lease.1.reviewer", 1)); !errors.Is(err, rolelease.ErrConditionFailed) {
			t.Errorf("a delete at a stale revision answered %v", err)
		}
		if entry := mustGet(t, b, "lease.1.reviewer"); string(entry.Value) != "b" || entry.Revision != 2 {
			t.Errorf("the refused writes changed the key to %+v", entry)
		}
		if _, err := apply(t, b, claim, rolelease.DeleteOp("lease.1.reviewer", 2)); err != nil {
			t.Fatalf("a delete at the revision read failed: %v", err)
		}
		if entry := mustGet(t, b, "lease.1.reviewer"); !entry.Deleted || entry.Revision != 3 {
			t.Errorf("the delete left %+v, not a delete marker at revision 3", entry)
		}
		if _, err := apply(t, b, claim, rolelease.CreateOp("lease.1.reviewer", []byte("d"))); err != nil {
			t.Errorf("a create over a delete marker failed: %v", err)
		}
		for _, want := range []uint64{5, 6} {
			applied, err := apply(t, b, []rolelease.WriteKind{rolelease.WriteProbe}, rolelease.PutOp(rolelease.ProbeKey, []byte("{}")))
			if err != nil || len(applied.Revisions) != 1 || applied.Revisions[0] != want {
				t.Errorf("a plain put answered %+v, %v; want it landed at revision %d whatever the key holds", applied, err, want)
			}
		}

		var wins sync.WaitGroup
		var mu sync.Mutex
		won := 0
		read := mustGet(t, b, "lease.1.reviewer")
		for range 100 {
			wins.Go(func() {
				if _, err := b.Apply(context.Background(), rolelease.NewBatch(testBucket, claim, rolelease.UpdateOp("lease.1.reviewer", []byte("x"), read.Revision))); err == nil {
					mu.Lock()
					won++
					mu.Unlock()
				}
			})
		}
		wins.Wait()
		if won != 1 {
			t.Errorf("%d of 100 compare-and-sets on one revision landed", won)
		}
	})
}

func TestAStaleReplicaReadServesAnOlderCutAndItsWriteFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := leasetest.NewBucket(testBucket, nil)
		b.Put("lease.1.reviewer", []byte("old"))
		cut := b.Cut()
		b.Put("lease.1.reviewer", []byte("new"))
		b.Lag(cut, 2)
		stale := mustGet(t, b, "lease.1.reviewer")
		if string(stale.Value) != "old" || stale.Revision != 1 || stale.UpTo != 1 {
			t.Fatalf("the stale replica answered %+v", stale)
		}
		listing, err := b.List(t.Context(), "lease.>")
		if err != nil || listing.LastSequence != 1 || len(listing.Entries) != 1 || string(listing.Entries[0].Value) != "old" {
			t.Fatalf("the stale replica's listing is %+v, %v", listing, err)
		}
		if _, err := apply(t, b, []rolelease.WriteKind{rolelease.WriteReceipt}, rolelease.UpdateOp("lease.1.reviewer", []byte("from-stale"), stale.Revision)); !errors.Is(err, rolelease.ErrConditionFailed) {
			t.Errorf("a write conditioned on the stale read answered %v", err)
		}
		if current := mustGet(t, b, "lease.1.reviewer"); string(current.Value) != "new" || current.UpTo != 2 {
			t.Errorf("after the lag the leader answered %+v", current)
		}
	})
}

func TestANotFoundAnswerForALiveKeyIsNotAbsence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := leasetest.NewBucket(testBucket, nil)
		b.Put("lease.1.reviewer", []byte("v"))
		b.NotFoundOnce("lease.1.reviewer")
		if _, err := b.Get(t.Context(), "lease.1.reviewer"); !errors.Is(err, rolelease.ErrNotFound) {
			t.Fatalf("the first read answered %v, not not-found", err)
		}
		if absent, err := b.Absent(t.Context(), "lease.1.reviewer"); err != nil || absent {
			t.Errorf("the leader's check of the live key answered absent %v, %v", absent, err)
		}
		mustGet(t, b, "lease.1.reviewer")
		if absent, err := b.Absent(t.Context(), "lease.2.reviewer"); err != nil || !absent {
			t.Errorf("the leader's check of a key that never held a value answered %v, %v", absent, err)
		}
		b.Unreadable("lease.1.reviewer", true)
		if _, err := b.Absent(t.Context(), "lease.1.reviewer"); !errors.Is(err, rolelease.ErrUnreadableSubject) {
			t.Errorf("the check of a stored but unreadable subject answered %v", err)
		}
	})
}

func TestAFullBucketRefusesAnUpdateAndADelete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := leasetest.NewBucket(testBucket, nil)
		rev := b.Put("lease.1.reviewer", []byte("a long value"))
		b.Put("lease.2.reviewer", []byte("v"))
		b.SetMaxBytes(b.StoredBytes())
		kinds := []rolelease.WriteKind{rolelease.WriteRelease}
		if _, err := apply(t, b, kinds, rolelease.UpdateOp("lease.1.reviewer", []byte("s"), rev)); !errors.Is(err, rolelease.ErrStoreFull) {
			t.Errorf("an update that shrinks the value answered %v at a full bucket", err)
		}
		if _, err := apply(t, b, kinds, rolelease.DeleteOp("lease.1.reviewer", rev)); !errors.Is(err, rolelease.ErrStoreFull) {
			t.Errorf("a delete answered %v at a full bucket", err)
		}
		if entry := mustGet(t, b, "lease.1.reviewer"); string(entry.Value) != "a long value" || b.LastSequence() != 2 {
			t.Errorf("the refused writes stored something: %+v at sequence %d", entry, b.LastSequence())
		}
		update := leasetest.MessageBytes("lease.1.reviewer", []byte("s"))
		b.SetMaxBytes(b.StoredBytes() + update - 1)
		if _, err := apply(t, b, kinds, rolelease.UpdateOp("lease.1.reviewer", []byte("s"), rev)); !errors.Is(err, rolelease.ErrStoreFull) {
			t.Errorf("an update one byte past the limit, before its older version goes, answered %v", err)
		}
		b.SetMaxBytes(b.StoredBytes() + update)
		if _, err := apply(t, b, kinds, rolelease.UpdateOp("lease.1.reviewer", []byte("s"), rev)); err != nil {
			t.Errorf("an update within the limit failed: %v", err)
		}
		before := b.StoredBytes()
		b.SetMaxBytes(before + leasetest.MarkerBytes("lease.2.reviewer"))
		if _, err := apply(t, b, kinds, rolelease.DeleteOp("lease.2.reviewer", 2)); err != nil {
			t.Fatalf("a delete within the limit failed: %v", err)
		}
		if want := before - leasetest.MessageBytes("lease.2.reviewer", []byte("v")) + leasetest.MarkerBytes("lease.2.reviewer"); b.StoredBytes() != want {
			t.Errorf("after the delete the bucket holds %d bytes; want %d", b.StoredBytes(), want)
		}
	})
}

func TestABatchIsAtomic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := leasetest.NewBucket(testBucket, nil)
		rev := b.Put("ctl.1.reviewer", []byte(`{"open":0}`))
		kinds := []rolelease.WriteKind{rolelease.WriteControlStart}
		_, err := apply(t, b, kinds,
			rolelease.CreateOp("ctl.1.reviewer.fedcba9876543210fedcba9876543210", []byte("op")),
			rolelease.UpdateOp("ctl.1.reviewer", []byte(`{"open":1}`), rev+1),
		)
		if !errors.Is(err, rolelease.ErrConditionFailed) {
			t.Fatalf("a batch with one stale update answered %v", err)
		}
		if _, err := b.Get(t.Context(), "ctl.1.reviewer.fedcba9876543210fedcba9876543210"); !errors.Is(err, rolelease.ErrNotFound) || b.LastSequence() != 1 {
			t.Errorf("a refused batch landed its create: %v, sequence %d", err, b.LastSequence())
		}
		b.SetMaxBytes(b.StoredBytes() + leasetest.MessageBytes("ctl.1.reviewer.fedcba9876543210fedcba9876543210", []byte("op")))
		_, err = apply(t, b, kinds,
			rolelease.CreateOp("ctl.1.reviewer.fedcba9876543210fedcba9876543210", []byte("op")),
			rolelease.UpdateOp("ctl.1.reviewer", []byte(`{"open":1}`), rev),
		)
		if !errors.Is(err, rolelease.ErrStoreFull) || b.LastSequence() != 1 {
			t.Errorf("a batch past the byte limit answered %v and left sequence %d", err, b.LastSequence())
		}
		b.SetMaxBytes(0)
		applied, err := apply(t, b, kinds,
			rolelease.CreateOp("ctl.1.reviewer.fedcba9876543210fedcba9876543210", []byte("op")),
			rolelease.UpdateOp("ctl.1.reviewer", []byte(`{"open":1}`), rev),
		)
		if err != nil || len(applied.Revisions) != 2 || applied.Revisions[0] != 2 || applied.Revisions[1] != 3 {
			t.Errorf("the batch answered %+v, %v", applied, err)
		}
	})
}

func TestALostAnswerStillLands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		journal := leasetest.NewJournal()
		b := leasetest.NewBucket(testBucket, journal)
		b.LoseNextAnswer()
		if _, err := apply(t, b, []rolelease.WriteKind{rolelease.WriteFloor, rolelease.WritePendingSlot}, rolelease.CreateOp("lease.1.reviewer", []byte("v"))); !errors.Is(err, rolelease.ErrAnswerLost) {
			t.Fatalf("the write answered %v, not a lost answer", err)
		}
		if entry := mustGet(t, b, "lease.1.reviewer"); string(entry.Value) != "v" {
			t.Errorf("the write whose answer was lost did not land: %+v", entry)
		}
		if floors := journal.Floors(); len(floors) != 1 || floors[0].Class != rolelease.Settling || len(journal.DataStores()) != 0 {
			t.Errorf("the journal records floors %+v and data stores %+v", floors, journal.DataStores())
		}
	})
}

func TestRecreationEmptiesABucketAndARestoreBringsBackItsOwnCut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		leases := leasetest.NewBucket(testBucket, nil)
		succession := leasetest.NewBucket(rolelease.SuccessionBucket, nil)
		leases.Put("lease.1.reviewer", []byte("a"))
		succession.Put("markers", []byte("m1"))
		leasesCut := leases.Cut()
		leases.Put("lease.1.reviewer", []byte("b"))
		succession.Put("markers", []byte("m2"))
		succession.Skip(5)
		leases.Restore(leasesCut)
		if entry := mustGet(t, leases, "lease.1.reviewer"); string(entry.Value) != "a" || leases.LastSequence() != 1 {
			t.Errorf("the restored bucket holds %+v at sequence %d", entry, leases.LastSequence())
		}
		if entry := mustGet(t, succession, "markers"); string(entry.Value) != "m2" || succession.LastSequence() != 7 {
			t.Errorf("the restore of the lease bucket changed the succession bucket: %+v at %d", entry, succession.LastSequence())
		}
		if seq := leases.Put("lease.2.reviewer", []byte("c")); seq != 2 {
			t.Errorf("the restored bucket stored its next write at sequence %d", seq)
		}
		leases.Recreate()
		if absent, err := leases.Absent(t.Context(), "lease.1.reviewer"); err != nil || !absent || leases.LastSequence() != 0 || leases.StoredBytes() != 0 {
			t.Errorf("the recreated bucket is not empty: %v, %v, sequence %d", absent, err, leases.LastSequence())
		}
		if seq := leases.Put("lease.1.reviewer", []byte("d")); seq != 1 {
			t.Errorf("the recreated bucket stored its first write at sequence %d; its revisions start again", seq)
		}
	})
}

func TestAPurgeTakesNoVersionAboveTheOneThatItsCallerRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		journal := leasetest.NewJournal()
		b := leasetest.NewBucket(testBucket, journal)
		purge := func(key string, through uint64) error {
			return b.Purge(t.Context(), rolelease.Purge{Bucket: testBucket, Key: key, Through: through, Kind: rolelease.WriteOldPathOpening})
		}
		read := b.Put(rolelease.RebuiltClosedKey, []byte("5"))
		later := b.Put(rolelease.RebuiltClosedKey, []byte("6"))
		if err := purge(rolelease.RebuiltClosedKey, read); err != nil {
			t.Fatal(err)
		}
		if entry := mustGet(t, b, rolelease.RebuiltClosedKey); entry.Revision != later {
			t.Errorf("a purge through %d left %+v; want the later put at %d", read, entry, later)
		}
		b.SetMaxBytes(1)
		b.LoseNextAnswer()
		if err := purge(rolelease.RebuiltClosedKey, later); !errors.Is(err, rolelease.ErrAnswerLost) {
			t.Errorf("a purge whose answer is lost answers %v", err)
		}
		if absent, err := b.Absent(t.Context(), rolelease.RebuiltClosedKey); err != nil || !absent || b.LastSequence() != later {
			t.Errorf("after its purge the key is absent %t, %v, at sequence %d; want it gone with no message stored", absent, err, b.LastSequence())
		}
		if _, ok := b.Peek(rolelease.RebuiltClosedKey); ok {
			t.Error("the purge left a delete marker")
		}
		if err := b.Purge(t.Context(), rolelease.Purge{Bucket: rolelease.SuccessionBucket, Key: rolelease.RebuiltClosedKey, Through: later}); err == nil {
			t.Error("a purge for another bucket is answered")
		}
		if landed := journal.Of(rolelease.WriteOldPathOpening); len(landed) != 2 || landed[1].Keys[0] != rolelease.RebuiltClosedKey {
			t.Errorf("the journal records the purges %+v", landed)
		}
	})
}
