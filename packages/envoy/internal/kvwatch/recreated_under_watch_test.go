package kvwatch_test

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const recreateNoticeBound = 20 * time.Second

func TestABucketRecreatedUnderALiveWatcherIsReadWholeWithoutCheck(t *testing.T) {
	t.Parallel()
	for _, shape := range []struct {
		name       string
		oldWrites  int
		newRecords int
	}{
		{name: "old stream shorter", oldWrites: 3, newRecords: 40},
		{name: "old stream longer", oldWrites: 200, newRecords: 40},
	} {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			conn, kv := bucket(t, uri)
			for i := range shape.oldWrites {
				if _, err := kv.Put("ghost", fmt.Appendf(nil, "%d", i)); err != nil {
					t.Fatalf("put ghost: %v", err)
				}
			}
			var (
				mu            sync.Mutex
				w             *kvwatch.Watcher
				newApplied    []string
				whileFollowed []string
			)
			into := withApply{seen: newSeen(), before: func(entry natsgo.KeyValueEntry) {
				if entry.Key() == "ghost" {
					return
				}
				following := w.Following()
				mu.Lock()
				defer mu.Unlock()
				newApplied = append(newApplied, entry.Key())
				if following {
					whileFollowed = append(whileFollowed, entry.Key())
				}
			}}
			timers := &pending{}
			w = kvwatch.New("test cache", kv, into, kvwatch.WithAfterFunc(timers.afterFunc()),
				kvwatch.WithScanIdleAfterFunc(timers.idleFunc()))
			t.Cleanup(w.Stop)
			w.Start()
			eventually(t, "the first read's completion", w.Following)

			js := jetStream(t, conn)
			deleteTestBucket(t, js)
			recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: testBucketName})
			keys := make([]string, shape.newRecords)
			for i := range keys {
				keys[i] = fmt.Sprintf("fresh-%02d", i)
				if _, err := recreated.Put(keys[i], []byte("new")); err != nil {
					t.Fatalf("put %s: %v", keys[i], err)
				}
			}

			probe := timers.lastBut(t, rereadNow, bus.AbandonedWatcherDrain)
			if probe.delay > recreateNoticeBound {
				t.Fatalf("stream probe delay = %v, want at most %v", probe.delay, recreateNoticeBound)
			}
			probe.fire()
			timers.last(t, rereadNow).fire()

			whole := func() (string, bool) {
				ghost, following, epoch := into.has("ghost"), w.Following(), w.Epoch()
				missing := 0
				for _, key := range keys {
					if !into.has(key) {
						missing++
					}
				}
				mu.Lock()
				applied := len(newApplied)
				mu.Unlock()
				reading := fmt.Sprintf("ghost kept %v, %d of %d new records missing, Following %v, Epoch %d (%d new records applied)",
					ghost, missing, len(keys), following, epoch, applied)
				return reading, !ghost && following && epoch == 1 && missing == 0
			}
			testwait.Until(t, "the new bucket to be read whole in epoch 1 without Check", whole)
			mu.Lock()
			followed := append([]string(nil), whileFollowed...)
			mu.Unlock()
			if len(followed) > 0 {
				t.Errorf("%d records of the new bucket were applied while the copy still reported Following (first %q); want following stopped before any of them",
					len(followed), followed[0])
			}
		})
	}
}

// Only a recreated bucket's first read drops the copy's fences, so a record older than a row can
// remove that row: a delete marker, or a value that the cache cannot decode. Here it removes k,
// which this listener writes through its copy once the new bucket's consumer has sent the older
// record. k is written again before its delivery, so the older record is all the read sees of it.
// A read that has to list its keys may have missed a record, and nothing it saw vouches for a row:
// it completes nothing and is read again, and the re-read keeps its fences. The older record can also
// arrive after that list, as where an unwatched record makes the read list at its scan's end. A
// read that a disconnect ended arms no re-read, since the reconnect's Rewatch reads the bucket.
func TestARecreatedBucketsReadThatMissedARecordIsReadAgain(t *testing.T) {
	t.Parallel()
	for _, first := range []struct {
		name    string
		old     func(t *testing.T, kv bus.KeyValue)
		sent    uint64
		scanned bool
		keys    string
		window  []string
		drops   bool
	}{
		{name: "the scan holds a marker of k", old: markDeleted, sent: 2, scanned: true, window: []string{"a.j"}},
		{name: "the scan holds a value of k that the cache refuses", old: putRefused, sent: 1, scanned: true, window: []string{"a.j"}},
		{name: "a marker of k arrives after the list", old: markDeleted, sent: 2, keys: "a.*", window: []string{"a.j", "b.unwatched"}},
		{name: "k is new in the bucket", old: func(*testing.T, bus.KeyValue) {}, scanned: true, window: []string{"a.j"}},
		{name: "its connection drops as it waits", old: markDeleted, sent: 2, keys: "a.*", window: []string{"a.j", "b.unwatched"}, drops: true},
	} {
		t.Run(first.name, func(t *testing.T) {
			t.Parallel()
			conn, old := bucket(t, testnats.URL(t))
			into := &seen{keys: kvwatch.NewCopy(kvwatch.Rows[bool]{Decode: func(entry kvwatch.Entry) (bool, bool, error) {
				if string(entry.Value) == refusedValue {
					return false, false, errors.New("test: a value the cache refuses")
				}
				return true, true, nil
			}})}
			timers, now := &pending{}, newClock()
			options := []kvwatch.Option{kvwatch.WithNow(now.Now), kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(timers.idleFunc()), kvwatchtest.WithoutStreamProbe()}
			if first.keys != "" {
				options = append(options, kvwatch.WithKeys(first.keys))
			}
			w := kvwatch.New("test cache", old, into, options...)
			t.Cleanup(w.Stop)
			w.Start()
			eventually(t, "the first read's completion", w.Following)

			kv := wrap(t, conn, recreate(t, conn))
			if first.scanned {
				first.old(t, kv)
			}
			paused := newPausedWatch(t, kv.Streams())
			made := func() {
				if !first.scanned {
					first.old(t, kv)
				}
			}
			returned := watchOnInBackground(t, w, scripted(kv, paused.stepOnceSent(cmp.Or(first.keys, jetstream.AllKeys), first.sent, made)).handle())
			wait(t, paused.held.created, "the new bucket's watch to pause its consumer")
			handle, epoch := w.Handle()
			if outcome := into.putThrough(t, w, handle, epoch, "a.k"); outcome != kvwatch.Applied {
				t.Fatalf("the window write of a.k into the copy came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
			}
			putKeys(t, kv, first.window...)
			paused.held.let()
			returned()
			eventually(t, "the read to wait past its scan's end", func() bool { return kvwatch.Waiting(w) })
			putKeys(t, kv, "a.k")
			if first.drops {
				w.Disconnected()
			}
			paused.resume(t)
			eventually(t, "the read to complete, or to be read again", func() bool {
				return first.drops || w.Following() || len(timers.armed(readAgainAfter)) != 0
			})
			putKeys(t, kv, "a.later")
			eventually(t, "the consumer's delivery of a later record", func() bool { return into.has("a.later") })
			rereads := 1
			if first.drops {
				rereads = 0
			}
			if armed := len(timers.armed(readAgainAfter)); armed != rereads || w.Following() {
				t.Fatalf("after the gap and a later record: %d re-reads armed, Following %v; want %d re-reads, not following", armed, w.Following(), rereads)
			}
			if first.drops {
				return
			}
			now.advance(pastTheBound)
			if err := w.ReadErr(); !errors.Is(err, kvwatch.ErrReadIncomplete) || !strings.Contains(err.Error(), "its bucket was recreated") {
				t.Fatalf("ReadErr past the stale bound = %v, want %v naming the recreated bucket", err, kvwatch.ErrReadIncomplete)
			}
			timers.last(t, readAgainAfter).fire()
			eventually(t, "the re-read's completion", w.Following)
			if got, want := into.keyList(), []string{"a.j", "a.k", "a.later"}; !slices.Equal(got, want) {
				t.Fatalf("the completed read's copy holds %v, want %v", got, want)
			}
		})
	}
}

type heldBegin struct {
	*windowCache
	reached, let chan struct{}
}

func (c heldBegin) BeginRead(read kvwatch.Read) {
	if read.Recreated {
		close(c.reached)
		<-c.let
	}
	c.windowCache.BeginRead(read)
}

// Two watches of a recreated bucket overlap. The consumers of both have sent k's old delete marker,
// and then this listener writes k through its copy, in the window of both. The first read finds the
// bucket recreated and drops the copy's fences, so the marker evicts k. The second read is not the
// one that found the recreate, yet its window write is gone. k is written again before its
// delivery, and the second read meets the gap. Its watch may begin before the first read does, or
// once the first read has moved the epoch and has not yet dropped the fences.
func TestAReadThatOverlapsARecreatedBucketsFirstReadKeepsItsWindowWrite(t *testing.T) {
	t.Parallel()
	for _, begun := range []struct {
		name          string
		afterTheEpoch bool
	}{
		{name: "its watch begins before the first read"},
		{name: "its watch begins once the epoch has moved, before the fences go", afterTheEpoch: true},
	} {
		t.Run(begun.name, func(t *testing.T) {
			t.Parallel()
			conn, old := bucket(t, testnats.URL(t))
			cache := newWindowCache(3)
			begin := heldBegin{windowCache: cache, reached: make(chan struct{}), let: make(chan struct{})}
			dropFences := sync.OnceFunc(func() { close(begin.let) })
			timers := &pending{}
			w := kvwatch.New("test cache", old, begin, kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(timers.idleFunc()),
				kvwatchtest.WithoutStreamProbe())
			t.Cleanup(w.Stop)
			t.Cleanup(cache.letGo)
			t.Cleanup(dropFences)
			w.Start()
			eventually(t, "the first read's completion", func() bool { return len(cache.completions()) == 1 })

			kv := wrap(t, conn, recreate(t, conn))
			putKeys(t, kv, "k")
			if err := kv.Delete("k"); err != nil {
				t.Fatalf("delete k: %v", err)
			}
			overlap := func() (*pausedWatch, func()) {
				paused := newPausedWatch(t, kv.Streams())
				returned := watchOnInBackground(t, w, scripted(kv, paused.stepOnceSent(jetstream.AllKeys, 2, func() {})).handle())
				wait(t, paused.held.created, "a watch of the new bucket to pause its consumer")
				return paused, returned
			}
			var second *pausedWatch
			var secondReturned func()
			if !begun.afterTheEpoch {
				second, secondReturned = overlap()
			}
			first, firstReturned := overlap()
			first.held.let()
			wait(t, begin.reached, "the first read to have moved the epoch, with the fences still there")
			if begun.afterTheEpoch {
				second, secondReturned = overlap()
			}
			handle, epoch := w.Handle()
			if outcome := cache.putThrough(t, w, handle, epoch, "k"); outcome != kvwatch.Applied {
				t.Fatalf("the window write of k into the copy came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
			}
			putKeys(t, kv, "j")
			dropFences()
			firstReturned()
			eventually(t, "the first read to wait past its scan's end", func() bool { return kvwatch.Waiting(w) })
			idles := len(timers.idleWaits())
			second.held.let()
			secondReturned()
			eventually(t, "the second read to wait past its scan's end", func() bool { return kvwatch.Waiting(w) && len(timers.idleWaits()) >= idles+2 })
			if reads := cache.reads(); len(reads) != 3 || !reads[1].Recreated || reads[2].Recreated {
				t.Fatalf("UNKNOWN: the reads begun are %+v; want the first, a recreated one and one that is not", reads)
			}
			putKeys(t, kv, "k")
			second.resume(t)
			eventually(t, "the second read to complete, or to be read again", func() bool {
				return cache.targetDone() || len(timers.armed(readAgainAfter)) != 0
			})
			if got := bucketKeys(t, kv); !slices.Contains(got, "k") {
				t.Fatalf("UNKNOWN: the bucket holds %v", got)
			}
			if cache.targetDone() && !cache.has("k") {
				t.Fatalf("the second read completed without k, which this listener wrote in its window and the bucket holds: the copy holds %v", cache.keyList())
			}
		})
	}
}

const refusedValue = "refused"

func putRefused(t *testing.T, kv bus.KeyValue) {
	t.Helper()
	if _, err := kv.Put("a.k", []byte(refusedValue)); err != nil {
		t.Fatalf("put a.k: %v", err)
	}
}

func markDeleted(t *testing.T, kv bus.KeyValue) {
	t.Helper()
	putKeys(t, kv, "a.k")
	if err := kv.Delete("a.k"); err != nil {
		t.Fatalf("delete a.k: %v", err)
	}
}
