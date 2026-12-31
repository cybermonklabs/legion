package kvwatch_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	natsgo "github.com/nats-io/nats.go"
)

// A store captures its handle and epoch before it writes (Watcher.Handle; the session registry's
// PutWithin among them). A write it began before a bucket was deleted and created again can land in
// the new bucket after the new read's consumer was made, and its result reach the copy after the
// install moved the epoch and before the read began: the copy refuses that result for its epoch.
// The read still keeps the key, because its consumer delivers the record before the read
// completes.
func TestARecreatedReadKeepsAnOldHandlesResultTakenAfterTheEpochMoved(t *testing.T) {
	t.Parallel()
	const key = "written-through-the-old-handle"
	uri := testnats.URL(t)
	conn, kv := bucket(t, uri)
	cache := newWindowCache(2)
	timers := &pending{}
	w := kvwatch.New("test cache", kv, cache, kvwatch.WithAfterFunc(timers.afterFunc()), kvwatchtest.WithoutStreamProbe())
	t.Cleanup(w.Stop)
	t.Cleanup(cache.letGo)
	w.Start()
	eventually(t, "the first read's completion", func() bool { return len(cache.completions()) == 1 })
	oldKV, oldEpoch := w.Handle()

	js := jetStream(t, conn)
	deleteTestBucket(t, js)
	recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: testBucketName})
	outcomes := make(chan kvwatch.Outcome, 1)
	cache.beforeTarget(func(kvwatch.Read) {
		if epoch := w.Epoch(); epoch == oldEpoch {
			t.Errorf("before the recreated read began the epoch is still %d: the install did not move it", epoch)
		}
		revision, err := oldKV.Put(key, []byte("1"))
		if err != nil {
			t.Errorf("put %s through the old handle: %v", key, err)
			outcomes <- kvwatch.Applied
			return
		}
		outcomes <- cache.putAt(w, oldEpoch, key, revision)
	})
	if err := kvwatch.WatchOn(w, wrap(t, conn, recreated)); err != nil {
		t.Fatalf("the recreated bucket's watch: %v", err)
	}
	if outcome := <-outcomes; outcome != kvwatch.Dropped {
		t.Fatalf("the old handle's result came to outcome %d after the epoch moved, want Dropped (%d)", outcome, kvwatch.Dropped)
	}
	eventually(t, "the recreated bucket's read to complete", cache.targetDone)
	if got, want := bucketKeys(t, kv), []string{key}; !slices.Equal(got, want) {
		t.Fatalf("the new bucket holds %v, want %v", got, want)
	}
	if !cache.has(key) {
		t.Fatalf("the recreated bucket's read left %s out of the copy, which the new bucket holds: the copy holds %v", key, cache.keyList())
	}
}

// A key the first read delivered can be gone from the bucket by the time a later read completes: a
// write updated it in the window, through the copy, and then a delete removed it from the bucket
// alone, while nothing else delivered that delete (the connection the replaced watcher read
// through is gone, as a reconnect's read finds it). The read's consumer delivers the delete before
// the read completes, so the row is gone.
//
// The window's write and delete wait until the reconnect's watch has received its whole scan, its
// nil included (createdThenWritten): stored before the consumer delivered the scan's record of the
// key, they would replace that record in the bucket, and the scan itself would deliver the delete.
func TestAReadRemovesAScannedKeyTheBucketDeletedInItsWindow(t *testing.T) {
	t.Parallel()
	const scannedThenDeleted = "scanned-then-deleted"
	uri := testnats.URL(t)
	lost, kv := clientBucket(t, uri)
	putKeys(t, kv, scannedThenDeleted)
	cache := newWindowCache(2)
	timers := &pending{}
	w := kvwatch.New("test cache", kv, cache, kvwatch.WithAfterFunc(timers.afterFunc()), kvwatchtest.WithoutStreamProbe())
	t.Cleanup(w.Stop)
	t.Cleanup(cache.letGo)
	w.Start()
	eventually(t, "the first read's completion", func() bool { return len(cache.completions()) == 1 })
	if !cache.has(scannedThenDeleted) {
		t.Fatalf("the first read did not deliver %s", scannedThenDeleted)
	}

	bustest.Close(t, lost)
	eventually(t, "the first watcher's end", func() bool { return w.Err() != nil })
	_, live := bucket(t, uri)
	held := newCreatedThenWritten(t)
	returned := watchOnInBackground(t, w, scripted(live, held.step()).handle())
	wait(t, held.scanned, "the reconnect's watch to receive its whole scan")
	if outcome := cache.putThrough(t, w, live, w.Epoch(), scannedThenDeleted); outcome != kvwatch.Applied {
		t.Fatalf("the window write of %s came to outcome %d, want Applied (%d)", scannedThenDeleted, outcome, kvwatch.Applied)
	}
	if err := live.Delete(scannedThenDeleted); err != nil {
		t.Fatalf("delete %s from the bucket: %v", scannedThenDeleted, err)
	}
	held.let()
	held.deliverLater()
	returned()
	eventually(t, "the reconnect's read to complete", cache.targetDone)
	if cache.has(scannedThenDeleted) {
		t.Fatalf("the completed read kept %s, which the bucket deleted in its window: the copy holds %v", scannedThenDeleted, cache.keyList())
	}
}

// A write another writer makes in the read's window - another listener's, which this copy holds
// no trace of - is in no list of keys the copy knows, and not in the read's scan. The read keeps
// it anyway: its consumer delivers the write before the read completes. So does a key longer than
// a filtered watch could name (testnats.LegacyKeys' readable one), which the read's watch of every
// key delivers like any other.
func TestAReadKeepsWritesAnotherWriterMadeInItsWindow(t *testing.T) {
	t.Parallel()
	const written = "written-by-another-listener"
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	_, other := bucket(t, uri)
	legacy, _ := testnats.LegacyKeys(testBucketName, "k")
	held := newHeldCreate(t)
	cache := newWindowCache(1)
	timers := &pending{}
	w := kvwatch.New("test cache", scripted(kv, held.step()).handle(), cache, kvwatch.WithAfterFunc(timers.afterFunc()), kvwatchtest.WithoutStreamProbe())
	t.Cleanup(w.Stop)
	t.Cleanup(cache.letGo)
	w.Start()

	wait(t, held.created, "the first read's watch to make its consumer")
	if _, err := other.Put(written, []byte("1")); err != nil {
		t.Fatalf("put %s on the other connection: %v", written, err)
	}
	if _, err := other.Legacy().Put(legacy, []byte("1")); err != nil {
		t.Fatalf("put the legacy-length key on the other connection: %v", err)
	}
	held.let()
	eventually(t, "the read's completion", cache.targetDone)
	if !cache.has(written) || !cache.has(legacy) {
		t.Fatalf("the completed read left the copy holding %d keys %v, want %s and the %d-byte key another writer wrote in its window",
			len(cache.keyList()), shortKeys(cache.keyList()), written, len(legacy))
	}
}

func shortKeys(keys []string) []string {
	short := make([]string, len(keys))
	for i, key := range keys {
		if len(key) > 40 {
			key = fmt.Sprintf("<%d-byte key>", len(key))
		}
		short[i] = key
	}
	return short
}
