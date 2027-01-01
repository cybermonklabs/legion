package kvwatch_test

import (
	"context"
	"sync"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type heldStopKV struct {
	jetstream.KeyValue
	entered, release, returned chan struct{}
	entering, returning        sync.Once
}

func newHeldStopKV(kv jetstream.KeyValue) *heldStopKV {
	return &heldStopKV{KeyValue: kv, entered: make(chan struct{}), release: make(chan struct{}), returned: make(chan struct{})}
}

func (k *heldStopKV) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := k.KeyValue.Watch(ctx, keys, opts...)
	if err != nil {
		return nil, err
	}
	return &heldStopWatcher{KeyWatcher: watcher, kv: k}, nil
}

type heldStopWatcher struct {
	jetstream.KeyWatcher
	kv *heldStopKV
}

func (w *heldStopWatcher) Stop() error {
	w.kv.entering.Do(func() { close(w.kv.entered) })
	<-w.kv.release
	err := w.KeyWatcher.Stop()
	w.kv.returning.Do(func() { close(w.kv.returned) })
	return err
}

func TestAWatchsRunDoesNotWaitOutThePreviousWatchersDelete(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ends bool
	}{
		{name: "a live run waits for the stop"},
		{name: "a run that ends does not", ends: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			_, kv := bucket(t, uri)
			held := newHeldStopKV(kv.WatchHandle())
			var releasing sync.Once
			release := func() { releasing.Do(func() { close(held.release) }) }
			into := newSeen()
			w := kvwatch.New("test cache", bus.NewKeyValue(kv.Legacy(), held, kv.Streams()), into, answeredRewatch(t), kvwatchtest.WithoutStreamProbe())
			t.Cleanup(w.Stop)
			t.Cleanup(release)
			w.Start()
			eventually(t, "the first read's completion", w.Following)

			conn := bustest.HeldClient(t, uri).Connection()
			run, end := context.WithCancel(context.Background())
			t.Cleanup(end)
			watching := make(chan uint64, 1)
			rewatched := make(chan error, 1)
			go func() {
				watching <- goroutinetest.ID()
				rewatched <- w.Rewatch(run, conn)
			}()
			id := testwait.Receive(t, "the Rewatch goroutine id", watching)
			testwait.Receive(t, "the Rewatch to stop the watcher it replaced", held.entered)
			type watchResult struct {
				returned bool
				err      error
			}
			result := testwait.Until(t, "Rewatch to wait on the held stop or return prematurely", func() (watchResult, bool) {
				select {
				case err := <-rewatched:
					return watchResult{returned: true, err: err}, true
				default:
					return watchResult{}, waitsInWatch(id)
				}
			})
			if result.returned {
				t.Fatalf("a Rewatch under a live run returned (%v) while the replaced watcher's Stop was still held", result.err)
			}

			if tc.ends {
				end()
				if err := testwait.Receive(t, "the Rewatch to return once its run ended", rewatched); err != nil {
					t.Fatalf("rewatch: %v", err)
				}
				select {
				case <-held.returned:
					t.Fatal("the replaced watcher's Stop returned before it was released; the test proves nothing")
				default:
				}
			} else {
				release()
				if err := testwait.Receive(t, "the Rewatch to return once the replaced watcher's Stop returned", rewatched); err != nil {
					t.Fatalf("rewatch: %v", err)
				}
				select {
				case <-held.returned:
				default:
					t.Fatal("a Rewatch under a live run returned before the replaced watcher's Stop did")
				}
			}

			if err := w.Err(); err != nil {
				t.Fatalf("the replacement watcher ended: %v", err)
			}
			if _, err := w.KV().Put("after-the-rewatch", []byte("1")); err != nil {
				t.Fatalf("put: %v", err)
			}
			eventually(t, "the replacement watcher's delivery", func() bool { return into.has("after-the-rewatch") })
		})
	}
}
