package kvwatch_test

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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

// Only a recreated bucket's first read drops the copy's fences, so a delete marker older than a row
// can remove that row: here k, which this listener writes through its copy once the new bucket's
// consumer has sent k's marker. k is written again before that record is delivered, so the marker
// is all the read sees of it. The read cannot tell such a key from a deleted one: once it meets a
// gap, it completes nothing and is read again, and the re-read keeps its fences. A marker can also
// arrive after the read has listed its keys, as where an unwatched record makes it list at its
// scan's end. A read that delivered no marker has removed no row and completes, and one that a
// disconnect ended arms no re-read, since the reconnect's Rewatch reads the bucket.
func TestARecreatedBucketsReadThatMissedARecordAfterAMarkerIsReadAgain(t *testing.T) {
	t.Parallel()
	for _, first := range []struct {
		name            string
		scanned, marked bool
		keys            string
		window          []string
		drops           bool
		rereads         int
	}{
		{name: "the scan holds a marker of k", scanned: true, marked: true, window: []string{"a.j"}, rereads: 1},
		{name: "a marker of k arrives after the list", marked: true, keys: "a.*", window: []string{"a.j", "b.unwatched"}, rereads: 1},
		{name: "its connection drops as it waits", marked: true, keys: "a.*", window: []string{"a.j", "b.unwatched"}, drops: true},
		{name: "k is new in the bucket", window: []string{"a.j"}},
	} {
		t.Run(first.name, func(t *testing.T) {
			t.Parallel()
			conn, old := bucket(t, testnats.URL(t))
			into := newSeen()
			timers := &pending{}
			options := []kvwatch.Option{kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(timers.idleFunc()), kvwatch.WithStreamProbeInterval(0)}
			if first.keys != "" {
				options = append(options, kvwatch.WithKeys(first.keys))
			}
			w := kvwatch.New("test cache", old, into, options...)
			t.Cleanup(w.Stop)
			w.Start()
			eventually(t, "the first read's completion", w.Following)

			kv := wrap(t, conn, recreate(t, conn))
			mark := func() {
				putKeys(t, kv, "a.k")
				if err := kv.Delete("a.k"); err != nil {
					t.Fatalf("delete a.k: %v", err)
				}
			}
			if first.marked && first.scanned {
				mark()
			}
			paused := newPausedWatch(t, kv.Streams())
			returned := watchOnInBackground(t, w, scripted(kv, func(ctx context.Context, bucketKV jetstream.KeyValue) (jetstream.KeyWatcher, error) {
				before, err := paused.consumers(ctx)
				if err != nil {
					return nil, err
				}
				watcher, err := bucketKV.Watch(ctx, cmp.Or(first.keys, jetstream.AllKeys))
				if err != nil {
					return nil, err
				}
				if first.marked && !first.scanned {
					mark()
				}
				if first.marked {
					paused.awaitSent(t, ctx, before, 2)
				}
				if err := paused.pause(ctx, before); err != nil {
					return nil, err
				}
				close(paused.held.created)
				<-paused.held.release
				return watcher, nil
			}).handle())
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
			if rereads, completes := len(timers.armed(readAgainAfter)), first.rereads == 0 && !first.drops; rereads != first.rereads || w.Following() != completes {
				t.Fatalf("after the gap and a later record: %d re-reads armed, Following %v; want %d re-reads, Following %v", rereads, w.Following(), first.rereads, completes)
			}
			if first.drops {
				return
			}
			if first.rereads != 0 {
				timers.last(t, readAgainAfter).fire()
				eventually(t, "the re-read's completion", w.Following)
			}
			if got, want := into.keyList(), []string{"a.j", "a.k", "a.later"}; !slices.Equal(got, want) {
				t.Fatalf("the completed read's copy holds %v, want %v", got, want)
			}
		})
	}
}

func (p *pausedWatch) awaitSent(t *testing.T, ctx context.Context, before []string, sequence uint64) {
	t.Helper()
	stream, err := p.streams.Stream(ctx, "KV_"+testBucketName)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	eventually(t, "the consumer to have sent k's marker", func() bool {
		for info := range stream.ListConsumers(ctx).Info() {
			if !slices.Contains(before, info.Name) && info.Delivered.Stream >= sequence {
				return true
			}
		}
		return false
	})
}
