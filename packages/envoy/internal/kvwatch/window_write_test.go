package kvwatch_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	writtenInTheWindow   = "written-in-the-window"
	deletedFromTheBucket = "deleted-from-the-bucket"
	goneFromTheBucket    = "gone-from-the-bucket"
)

// A write that lands after a read's watch made its consumer and before the read began
// (Cache.BeginRead) is not in that read's scan: the consumer delivers it only after the scan's end.
// The read's completion must keep the row such a write left in the copy, which the bucket holds,
// rather than sweep it as a row the read found no evidence of: a swept row is missing from a copy
// that serves as complete until that later delivery. Every read path begins its read this way: the
// first read (Start), a reconnect's read (here WatchOn on the handle a Rewatch would open, held
// after its consumer is made), a re-read that the watcher starts itself and the read of a bucket
// deleted and created again. Each write goes as a store's does: through the epoch the watcher's Handle names
// before the write is made.
//
// The other two keys are the control that the read still removes what the bucket does not hold: a
// key deleted from the bucket in the same window, which the copy was never told of, and a row
// whose records the bucket no longer holds at all. A read that kept every row it did not see would
// fail both. In a recreated bucket's read the deleted key's write is sent before its delete, so that
// the read skips no revision: one that skips a revision is read again.
func TestAReadKeepsAWriteThatLandedAfterItsConsumerWasMade(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name      string
		read      int
		recreated bool
		handle    func(t *testing.T, kv bus.KeyValue, held *heldCreate) bus.KeyValue
		begin     func(t *testing.T, w *kvwatch.Watcher, conn *natsgo.Conn, kv bus.KeyValue, held *heldCreate) func()
	}{
		{
			name: "the first read",
			read: 1,
			handle: func(_ *testing.T, kv bus.KeyValue, held *heldCreate) bus.KeyValue {
				return scripted(kv, held.step()).handle()
			},
			begin: func(_ *testing.T, w *kvwatch.Watcher, _ *natsgo.Conn, _ bus.KeyValue, _ *heldCreate) func() {
				w.Start()
				return func() {}
			},
		},
		{
			name: "a reconnect's read",
			read: 2,
			handle: func(t *testing.T, kv bus.KeyValue, _ *heldCreate) bus.KeyValue {
				_, gen1 := holdsAfter(t, 2)
				return scripted(kv, gen1).handle()
			},
			begin: func(t *testing.T, w *kvwatch.Watcher, _ *natsgo.Conn, kv bus.KeyValue, held *heldCreate) func() {
				w.Disconnected()
				return watchOnInBackground(t, w, scripted(kv, held.step()).handle())
			},
		},
		{
			name: "a re-read of the watcher's own",
			read: 2,
			handle: func(t *testing.T, kv bus.KeyValue, held *heldCreate) bus.KeyValue {
				_, gen1 := holdsAfter(t, 2)
				return scripted(kv, gen1, held.step()).handle()
			},
			begin: func(t *testing.T, w *kvwatch.Watcher, _ *natsgo.Conn, _ bus.KeyValue, _ *heldCreate) func() {
				return inBackground(t, func() error { return kvwatch.RereadOn(w, w.KV(), kvwatch.Generation(w)) })
			},
		},
		{
			name:      "a recreated bucket's read",
			read:      2,
			recreated: true,
			handle:    func(_ *testing.T, kv bus.KeyValue, _ *heldCreate) bus.KeyValue { return kv },
			begin: func(t *testing.T, w *kvwatch.Watcher, conn *natsgo.Conn, _ bus.KeyValue, held *heldCreate) func() {
				js := jetStream(t, conn)
				deleteTestBucket(t, js)
				recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: testBucketName})
				return watchOnInBackground(t, w, scripted(wrap(t, conn, recreated), held.step()).handle())
			},
		},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			conn, kv := bucket(t, uri)
			goneRevision, err := kv.Put(goneFromTheBucket, []byte("1"))
			if err != nil {
				t.Fatalf("put %s: %v", goneFromTheBucket, err)
			}
			held := newHeldCreate(t)
			cache := newWindowCache(path.read)
			w := kvwatch.New("test cache", path.handle(t, kv, held), cache, kvwatch.WithAfterFunc((&pending{}).afterFunc()), kvwatchtest.WithoutStreamProbe())
			t.Cleanup(w.Stop)
			t.Cleanup(cache.letGo)

			if path.read == 1 {
				if outcome := cache.put(w, goneFromTheBucket, goneRevision); outcome != kvwatch.Applied {
					t.Fatalf("the write of %s into the copy came to outcome %d, want Applied (%d)", goneFromTheBucket, outcome, kvwatch.Applied)
				}
			} else {
				w.Start()
				eventually(t, "the first read's completion", func() bool { return len(cache.completions()) == 1 })
				if !cache.has(goneFromTheBucket) {
					t.Fatalf("the first read did not deliver %s", goneFromTheBucket)
				}
			}
			purgeKey(t, conn, goneFromTheBucket)
			if _, err := kv.Get(goneFromTheBucket); !errors.Is(err, natsgo.ErrKeyNotFound) {
				t.Fatalf("read %s after the purge: %v, want %v", goneFromTheBucket, err, natsgo.ErrKeyNotFound)
			}

			returned := path.begin(t, w, conn, kv, held)
			wait(t, held.created, "the read's watch to make its consumer")
			for _, key := range []string{writtenInTheWindow, deletedFromTheBucket} {
				if outcome := cache.writeThrough(t, w, key); outcome != kvwatch.Applied {
					t.Fatalf("the write of %s into the copy came to outcome %d, want Applied (%d)", key, outcome, kvwatch.Applied)
				}
			}
			state, err := kv.ReadStreamState(testwait.Context(t))
			if err != nil {
				t.Fatalf("read the bucket's stream state: %v", err)
			}
			if err := awaitSent(testwait.Context(t), kv.Streams(), nil, state.LastSeq); err != nil {
				t.Fatal(err)
			}
			if err := kv.Delete(deletedFromTheBucket); err != nil {
				t.Fatalf("delete %s from the bucket: %v", deletedFromTheBucket, err)
			}

			held.let()
			returned()
			eventually(t, "the read's completion", cache.targetDone)
			if reads := cache.reads(); len(reads) != path.read || reads[path.read-1].Recreated != path.recreated {
				t.Fatalf("reads begun %+v, want %d, the last one Recreated %v", reads, path.read, path.recreated)
			}
			if got, want := bucketKeys(t, kv), []string{writtenInTheWindow}; !slices.Equal(got, want) {
				t.Fatalf("the bucket holds %v, want %v", got, want)
			}
			if cache.has(deletedFromTheBucket) || cache.has(goneFromTheBucket) {
				t.Fatalf("the completed read left the copy holding %v, want %s and %s out of it", cache.keyList(), deletedFromTheBucket, goneFromTheBucket)
			}
			if !cache.has(writtenInTheWindow) {
				t.Fatalf("the completed read swept %s, which the bucket holds: the copy holds %v", writtenInTheWindow, cache.keyList())
			}

			cache.letGo()
			eventually(t, "the copy to hold what the bucket holds", func() bool {
				return slices.Equal(cache.keyList(), bucketKeys(t, kv))
			})
		})
	}
}

// A store captures the handle and its epoch before it writes (Watcher.Handle; the session
// registry's PutWithin among them), so a write it began before a bucket was deleted and created
// again carries the deleted bucket's epoch even when it lands in the new bucket. Landed after the
// new bucket's read made its consumer, and taken by the copy before that read was installed, it
// is in no scan, and no epoch can say which bucket took it: the read keeps the row because the
// bucket holds the key.
func TestARecreatedReadKeepsAWriteThroughAHandleCapturedBeforeIt(t *testing.T) {
	t.Parallel()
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
	held := newHeldCreate(t)
	returned := watchOnInBackground(t, w, scripted(wrap(t, conn, recreated), held.step()).handle())
	wait(t, held.created, "the recreated bucket's watch to make its consumer")
	if outcome := cache.putThrough(t, w, oldKV, oldEpoch, writtenInTheWindow); outcome != kvwatch.Applied {
		t.Fatalf("the write through the handle captured before the recreate came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
	}
	held.let()
	returned()
	eventually(t, "the recreated bucket's read to complete", cache.targetDone)

	if reads := cache.reads(); len(reads) != 2 || !reads[1].Recreated {
		t.Fatalf("reads begun %+v, want the first and a recreated one", reads)
	}
	if got, want := bucketKeys(t, kv), []string{writtenInTheWindow}; !slices.Equal(got, want) {
		t.Fatalf("the new bucket holds %v, want %v", got, want)
	}
	if !cache.has(writtenInTheWindow) {
		t.Fatalf("the recreated bucket's read swept %s, which the new bucket holds: the copy holds %v", writtenInTheWindow, cache.keyList())
	}
}

// A delete a store made in the deleted bucket can reach the copy late, as the session reaper's
// does: it deletes in the bucket, then takes the cache's lock and evicts
// (SessionRegistry.deleteGone). Reached after a write of the same key in the new bucket, which
// landed after the new read's consumer was made, it removes that write's row, and no scan delivers
// the write. The read sets the key to what the bucket holds before it completes.
func TestARecreatedReadRestoresARowADelayedDeleteOfTheOldBucketRemoved(t *testing.T) {
	t.Parallel()
	const key = "deleted-then-written-again"
	uri := testnats.URL(t)
	conn, kv := bucket(t, uri)
	if _, err := kv.Put(key, []byte("old")); err != nil {
		t.Fatalf("put %s in the old bucket: %v", key, err)
	}
	cache := newWindowCache(2)
	timers := &pending{}
	w := kvwatch.New("test cache", kv, cache, kvwatch.WithAfterFunc(timers.afterFunc()), kvwatchtest.WithoutStreamProbe())
	t.Cleanup(w.Stop)
	t.Cleanup(cache.letGo)
	w.Start()
	eventually(t, "the first read's completion", func() bool { return len(cache.completions()) == 1 })
	if !cache.has(key) {
		t.Fatalf("the first read did not deliver %s", key)
	}
	oldKV, oldEpoch := w.Handle()
	if err := oldKV.Delete(key); err != nil {
		t.Fatalf("delete %s from the old bucket: %v", key, err)
	}
	marker := lastRevision(t, oldKV, key)

	js := jetStream(t, conn)
	deleteTestBucket(t, js)
	recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: testBucketName})
	held := newHeldCreate(t)
	returned := watchOnInBackground(t, w, scripted(wrap(t, conn, recreated), held.step()).handle())
	wait(t, held.created, "the recreated bucket's watch to make its consumer")
	cache.writeThrough(t, w, key)
	if outcome := cache.evictAt(w, oldEpoch, key, marker); outcome != kvwatch.Applied || cache.has(key) {
		t.Fatalf("the late delete came to outcome %d with the row kept %v, want Applied (%d) and the row gone", outcome, cache.has(key), kvwatch.Applied)
	}
	held.let()
	returned()
	eventually(t, "the recreated bucket's read to complete", cache.targetDone)

	if got, want := bucketKeys(t, kv), []string{key}; !slices.Equal(got, want) {
		t.Fatalf("the new bucket holds %v, want %v", got, want)
	}
	if !cache.has(key) {
		t.Fatalf("the recreated bucket's read left %s out of the copy, which the new bucket holds: the copy holds %v", key, cache.keyList())
	}
}

// A watch whose stream read is answered late, with a stream since replaced, is discarded once a
// newer watch has installed (watch's older test). It must leave nothing behind that changes how
// the copy takes a write: a write-through older than a record the watcher delivered is still
// fenced out, and a write that lands in the window of a later read through the public Rewatch is
// still kept.
func TestAReadAfterAStaleWatchWasDiscardedKeepsItsWindowWrite(t *testing.T) {
	t.Parallel()
	const deliveredTwice = "delivered-twice"
	uri := testnats.URL(t)
	conn, kv := bucket(t, uri)
	cache := newWindowCache(3)
	timers := &pending{}
	w := kvwatch.New("test cache", kv, cache, kvwatch.WithAfterFunc(timers.afterFunc()), kvwatchtest.WithoutStreamProbe())
	t.Cleanup(w.Stop)
	t.Cleanup(cache.letGo)
	w.Start()
	eventually(t, "the first read's completion", func() bool { return len(cache.completions()) == 1 })

	stale := &heldStreamRead{JetStream: kv.Streams(), answered: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(stale.let)
	staleReturned := watchOnInBackground(t, w, bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), stale))
	wait(t, stale.answered, "the stale watch's stream read")

	js := jetStream(t, conn)
	deleteTestBucket(t, js)
	testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: testBucketName})
	if err := w.Rewatch(context.Background(), conn); err != nil {
		t.Fatalf("the Rewatch onto the new bucket: %v", err)
	}
	eventually(t, "the new bucket's read to complete", func() bool { return len(cache.completions()) == 2 })
	stale.let()
	staleReturned()
	if reads := cache.reads(); len(reads) != 2 || !reads[1].Recreated {
		t.Fatalf("reads begun %+v, want the first and the new bucket's, the stale watch discarded", reads)
	}

	first, err := kv.Put(deliveredTwice, []byte("1"))
	if err != nil {
		t.Fatalf("put %s: %v", deliveredTwice, err)
	}
	second, err := kv.Put(deliveredTwice, []byte("2"))
	if err != nil {
		t.Fatalf("put %s again: %v", deliveredTwice, err)
	}
	eventually(t, "the watcher's delivery of the second write", func() bool { return cache.fenceOf(w, deliveredTwice) == second })
	_, epoch := w.Handle()
	if outcome := cache.putAt(w, epoch, deliveredTwice, first); outcome != kvwatch.Fenced {
		t.Fatalf("a write-through at revision %d, after the watcher delivered %d, came to outcome %d, want Fenced (%d)", first, second, outcome, kvwatch.Fenced)
	}

	cache.beforeTarget(func(kvwatch.Read) {
		if outcome := cache.writeThrough(t, w, writtenInTheWindow); outcome != kvwatch.Applied {
			t.Errorf("the write of %s into the copy came to outcome %d, want Applied (%d)", writtenInTheWindow, outcome, kvwatch.Applied)
		}
	})
	if err := w.Rewatch(context.Background(), conn); err != nil {
		t.Fatalf("the Rewatch whose window holds the write: %v", err)
	}
	eventually(t, "the Rewatch's read to complete", cache.targetDone)
	if !cache.has(writtenInTheWindow) {
		t.Fatalf("the Rewatch's read swept %s, which the bucket holds: the copy holds %v", writtenInTheWindow, cache.keyList())
	}
}

// Two recreations in a row: a read of the first new bucket is installed after the second new
// bucket's read made its consumer, and a write lands in the second new bucket in that time. The
// read of the second new bucket keeps it.
func TestTwoRecreationsInARowKeepTheLaterBucketsWindowWrite(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn, kv := bucket(t, uri)
	cache := newWindowCache(3)
	timers := &pending{}
	w := kvwatch.New("test cache", kv, cache, kvwatch.WithAfterFunc(timers.afterFunc()), kvwatchtest.WithoutStreamProbe())
	t.Cleanup(w.Stop)
	t.Cleanup(cache.letGo)
	w.Start()
	eventually(t, "the first read's completion", func() bool { return len(cache.completions()) == 1 })

	js := jetStream(t, conn)
	deleteTestBucket(t, js)
	first := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: testBucketName})
	heldFirst := newHeldCreate(t)
	firstReturned := watchOnInBackground(t, w, scripted(wrap(t, conn, first), heldFirst.step()).handle())
	wait(t, heldFirst.created, "the first new bucket's watch to make its consumer")

	deleteTestBucket(t, js)
	second := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: testBucketName})
	heldSecond := newHeldCreate(t)
	secondReturned := watchOnInBackground(t, w, scripted(wrap(t, conn, second), heldSecond.step()).handle())
	wait(t, heldSecond.created, "the second new bucket's watch to make its consumer")

	if outcome := cache.writeThrough(t, w, writtenInTheWindow); outcome != kvwatch.Applied {
		t.Fatalf("the write of %s into the copy came to outcome %d, want Applied (%d)", writtenInTheWindow, outcome, kvwatch.Applied)
	}
	heldFirst.let()
	firstReturned()
	heldSecond.let()
	secondReturned()
	eventually(t, "the second new bucket's read to complete", cache.targetDone)

	if reads := cache.reads(); len(reads) != 3 || !reads[1].Recreated || !reads[2].Recreated {
		t.Fatalf("reads begun %+v, want the first and two recreated ones", reads)
	}
	if got, want := bucketKeys(t, kv), []string{writtenInTheWindow}; !slices.Equal(got, want) {
		t.Fatalf("the second new bucket holds %v, want %v", got, want)
	}
	if !cache.has(writtenInTheWindow) {
		t.Fatalf("the second new bucket's read swept %s, which that bucket holds: the copy holds %v", writtenInTheWindow, cache.keyList())
	}
}

// A re-read, a reconnect's read or a resync, can begin on a row R the copy holds from an earlier
// read that the bucket deleted before the re-read's watch made its consumer and another writer
// wrote again after it. The scan then delivers R's delete marker alone, and the consumer delivers
// R's new value only after the scan's nil. The copy hears of neither write any other way: the
// other writer is on a connection of its own, so no write-through marks R (kvwatch.Copy.Put). A
// re-read that completed at its scan's nil would follow its bucket without R, which the bucket
// holds; the re-read completes holding R's new value.
//
// The delete goes before the consumer is made and the write after it: nats.go counts each record
// stored when the consumer is made into the scan and delivers it before the nil (jetstream/kv.go,
// WatchFiltered's initPending), so the scan would deliver R's new value itself. The first watch
// holds every record after its scan's end (holdsAfter): that watcher runs until the re-read
// installs, and would otherwise hand the copy R's delete and new value before the re-read begins,
// and the copy would hold R whatever the re-read did.
func TestAReReadKeepsARowAnotherWriterRewroteInItsWindow(t *testing.T) {
	t.Parallel()
	const rewritten = "rewritten-in-the-window"
	for _, path := range []struct {
		name   string
		handle func(kv bus.KeyValue, gen1 watchStep, held *heldCreate) bus.KeyValue
		begin  func(t *testing.T, w *kvwatch.Watcher, kv bus.KeyValue, held *heldCreate) func()
	}{
		{
			name: "a reconnect's read",
			handle: func(kv bus.KeyValue, gen1 watchStep, _ *heldCreate) bus.KeyValue {
				return scripted(kv, gen1).handle()
			},
			begin: func(t *testing.T, w *kvwatch.Watcher, kv bus.KeyValue, held *heldCreate) func() {
				w.Disconnected()
				return watchOnInBackground(t, w, scripted(kv, held.step()).handle())
			},
		},
		{
			name: "a re-read of the watcher's own",
			handle: func(kv bus.KeyValue, gen1 watchStep, held *heldCreate) bus.KeyValue {
				return scripted(kv, gen1, held.step()).handle()
			},
			begin: func(t *testing.T, w *kvwatch.Watcher, _ bus.KeyValue, _ *heldCreate) func() {
				return inBackground(t, func() error { return kvwatch.RereadOn(w, w.KV(), kvwatch.Generation(w)) })
			},
		},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			_, kv := bucket(t, uri)
			_, other := bucket(t, uri)
			if _, err := kv.Put(rewritten, []byte("1")); err != nil {
				t.Fatalf("put %s: %v", rewritten, err)
			}
			_, gen1 := holdsAfter(t, 2)
			held := newHeldCreate(t)
			cache := newWindowCache(2)
			w := kvwatch.New("test cache", path.handle(kv, gen1, held), cache, kvwatch.WithAfterFunc((&pending{}).afterFunc()), kvwatchtest.WithoutStreamProbe())
			t.Cleanup(w.Stop)
			t.Cleanup(cache.letGo)
			w.Start()
			eventually(t, "the first read's completion", func() bool { return len(cache.completions()) == 1 })
			if !cache.has(rewritten) {
				t.Fatalf("the first read did not deliver %s", rewritten)
			}

			if err := kv.Delete(rewritten); err != nil {
				t.Fatalf("delete %s from the bucket: %v", rewritten, err)
			}
			returned := path.begin(t, w, kv, held)
			wait(t, held.created, "the re-read's watch to make its consumer")
			revision, err := other.Put(rewritten, []byte("2"))
			if err != nil {
				t.Fatalf("put %s through another writer: %v", rewritten, err)
			}

			held.let()
			returned()
			eventually(t, "the re-read's completion", cache.targetDone)
			if reads := cache.reads(); len(reads) != 2 || reads[1].Recreated {
				t.Fatalf("reads begun %+v, want the first and a re-read of the same bucket", reads)
			}
			if !cache.has(rewritten) || cache.fenceOf(w, rewritten) != revision {
				t.Fatalf("the completed re-read left the copy holding %v, %s at revision %d; want %s at revision %d, which another writer wrote in its window",
					cache.keyList(), rewritten, cache.fenceOf(w, rewritten), rewritten, revision)
			}
		})
	}
}

func TestAReadKeepsAKeyWrittenAfterItsScanPassedIt(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	putKeys(t, kv, "one", "two")
	into := newSeen()
	held := newHeldEnd(t)
	w := kvwatch.New("test cache", kv, into, kvwatchtest.WithoutStreamProbe())
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the first read's completion", w.Following)
	into.hold("gone-from-the-bucket")

	if err := kvwatch.WatchOn(w, scripted(kv, held.step()).handle()); err != nil {
		t.Fatalf("the second read's watch: %v", err)
	}
	wait(t, held.reached, "the second read to deliver every record")
	if outcome := into.put(w, "written-mid-scan", 1); outcome != kvwatch.Applied {
		t.Fatalf("the write into the copy came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
	}
	held.let()
	wait(t, held.handled, "the second read's end to be handled")
	if !w.Following() || len(into.completions()) != 2 {
		t.Fatalf("after the second read's end: Following %v, %d reads completed; want following, the start's and the second read completed",
			w.Following(), len(into.completions()))
	}
	if !into.has("written-mid-scan") || into.has("gone-from-the-bucket") || !into.has("one") || !into.has("two") {
		t.Fatalf("after the second read: written key %v, gone key %v, bucket keys %v and %v; want the written key and the bucket's kept, the gone key swept",
			into.has("written-mid-scan"), into.has("gone-from-the-bucket"), into.has("one"), into.has("two"))
	}
}

type windowCache struct {
	*seen
	target  int
	let     chan struct{}
	letOnce sync.Once

	mu     sync.Mutex
	begun  int
	done   bool
	before func(kvwatch.Read)
}

func newWindowCache(target int) *windowCache {
	return &windowCache{seen: newSeen(), target: target, let: make(chan struct{})}
}

func (c *windowCache) beforeTarget(before func(kvwatch.Read)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.before = before
}

func (c *windowCache) BeginRead(read kvwatch.Read) {
	c.mu.Lock()
	c.begun++
	var before func(kvwatch.Read)
	if c.begun == c.target {
		before = c.before
	}
	c.mu.Unlock()
	if before != nil {
		before(read)
	}
	c.seen.BeginRead(read)
}

func (c *windowCache) Apply(entry kvwatch.Entry, read kvwatch.Read) {
	c.mu.Lock()
	done := c.done
	c.mu.Unlock()
	if done {
		<-c.let
	}
	c.seen.Apply(entry, read)
}

func (c *windowCache) CompleteRead(read kvwatch.Read) {
	c.seen.CompleteRead(read)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.begun == c.target {
		c.done = true
	}
}

func (c *windowCache) targetDone() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.done
}

func (c *windowCache) letGo() { c.letOnce.Do(func() { close(c.let) }) }

func (s *seen) putThrough(t *testing.T, w *kvwatch.Watcher, kv bus.KeyValue, epoch uint64, key string) kvwatch.Outcome {
	t.Helper()
	revision, err := kv.Put(key, []byte("1"))
	if err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
	return s.putAt(w, epoch, key, revision)
}

func (s *seen) writeThrough(t *testing.T, w *kvwatch.Watcher, key string) kvwatch.Outcome {
	t.Helper()
	kv, epoch := w.Handle()
	return s.putThrough(t, w, kv, epoch, key)
}

func (s *seen) putAt(w *kvwatch.Watcher, epoch uint64, key string, revision uint64) kvwatch.Outcome {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.keys.Put(w, epoch, key, true, revision)
}

func (s *seen) evictAt(w *kvwatch.Watcher, epoch uint64, key string, revision uint64) kvwatch.Outcome {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.keys.Evict(w, epoch, key, revision)
}

func (s *seen) fenceOf(w *kvwatch.Watcher, key string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.keys.FenceFor(w.Epoch(), key)
}

func watchOnInBackground(t *testing.T, w *kvwatch.Watcher, kv bus.KeyValue) func() {
	return inBackground(t, func() error { return kvwatch.WatchOn(w, kv) })
}

func inBackground(t *testing.T, watch func() error) func() {
	done := make(chan error, 1)
	go func() { done <- watch() }()
	return func() {
		t.Helper()
		if err := testwait.Receive(t, "the watch to return", done); err != nil {
			t.Fatalf("the watch: %v", err)
		}
	}
}

type heldStreamRead struct {
	jetstream.JetStream
	answered, release chan struct{}
	first, released   sync.Once
}

func (s *heldStreamRead) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	stream, err := s.JetStream.Stream(ctx, name)
	s.first.Do(func() {
		close(s.answered)
		<-s.release
	})
	return stream, err
}

func (s *heldStreamRead) let() { s.released.Do(func() { close(s.release) }) }

func purgeKey(t *testing.T, conn *natsgo.Conn, key string) {
	t.Helper()
	subject := "$KV." + testBucketName + "." + key
	if err := jetStream(t, conn).PurgeStream("KV_"+testBucketName, &natsgo.StreamPurgeRequest{Subject: subject}); err != nil {
		t.Fatalf("purge %s: %v", subject, err)
	}
}

func lastRevision(t *testing.T, kv bus.KeyValue, key string) uint64 {
	t.Helper()
	history, err := kv.ReadHistory(testwait.Context(t), key)
	if err != nil || len(history) == 0 {
		t.Fatalf("read %s's history: %d records, %v", key, len(history), err)
	}
	return history[len(history)-1].Revision()
}
