package kvwatch_test

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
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
