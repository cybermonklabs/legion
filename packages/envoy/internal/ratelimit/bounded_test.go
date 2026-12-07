package ratelimit

import (
	"testing"
	"time"
)

// TestBoundedTakesABurstThenRefusesEmptyWithTheWait pins the bucket of each key: Burst takes at
// once, then Empty with the wait until the key's bucket holds one request, and one key's takes
// spend nothing of another's.
func TestBoundedTakesABurstThenRefusesEmptyWithTheWait(t *testing.T) {
	b := NewBounded(Limit{Every: time.Second, Burst: 2}, 10)
	for i := range 2 {
		if take, _ := b.TakeAt("a", t0); take != Taken {
			t.Fatalf("take %d of a burst of 2 = %v, want Taken", i+1, take)
		}
	}
	if take, wait := b.TakeAt("a", t0.Add(250*time.Millisecond)); take != Empty || wait != 750*time.Millisecond {
		t.Fatalf("the third take = %v after %v, want Empty after 750ms", take, wait)
	}
	if take, _ := b.TakeAt("b", t0); take != Taken {
		t.Fatalf("b's first take = %v, want Taken: a's takes spent b's bucket", take)
	}
	if take, _ := b.TakeAt("a", t0.Add(time.Second)); take != Taken {
		t.Fatalf("a's take once Every passed = %v, want Taken", take)
	}
}

// TestBoundedRefusesANewKeyWhileEveryKeptBucketHoldsSpending pins the memory bound: once the most
// buckets are kept and none is full, a new key is refused NoRoom with the wait until the first of
// them is full again, and no kept key loses what it spent; a bucket full again makes room, and so
// does a key the caller forgets.
func TestBoundedRefusesANewKeyWhileEveryKeptBucketHoldsSpending(t *testing.T) {
	b := NewBounded(Limit{Every: time.Second, Burst: 2}, 2)
	b.TakeAt("a", t0)
	b.TakeAt("b", t0.Add(500*time.Millisecond))
	if take, wait := b.TakeAt("c", t0.Add(500*time.Millisecond)); take != NoRoom || wait != 500*time.Millisecond {
		t.Fatalf("a third key while two buckets hold spending = %v after %v, want NoRoom after 500ms, when a's is full", take, wait)
	}
	b.TakeAt("a", t0.Add(500*time.Millisecond))
	if take, _ := b.TakeAt("a", t0.Add(500*time.Millisecond)); take != Empty {
		t.Fatalf("a's take after its burst = %v, want Empty: the refused key took a's spending away", take)
	}

	for _, key := range []string{"c", "d"} {
		if take, _ := b.TakeAt(key, t0.Add(3*time.Second)); take != Taken {
			t.Fatalf("key %s once the kept buckets are full again = %v, want Taken", key, take)
		}
	}
	if take, _ := b.TakeAt("e", t0.Add(3*time.Second)); take != NoRoom {
		t.Fatalf("a fifth key beside c's and d's spent buckets = %v, want NoRoom", take)
	}
	b.Forget("c")
	if take, _ := b.TakeAt("e", t0.Add(3*time.Second)); take != Taken {
		t.Fatalf("a fifth key once c is forgotten = %v, want Taken", take)
	}
}
