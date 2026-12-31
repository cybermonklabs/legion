package kvwatch_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type laggingConsumer struct {
	behind  chan jetstream.KeyValueEntry
	deliver chan jetstream.KeyValueEntry
}

func newLaggingConsumer() *laggingConsumer {
	return &laggingConsumer{behind: make(chan jetstream.KeyValueEntry, 16), deliver: make(chan jetstream.KeyValueEntry)}
}

func (l *laggingConsumer) step() watchStep {
	return func(ctx context.Context, kv jetstream.KeyValue) (jetstream.KeyWatcher, error) {
		watcher, err := kv.WatchAll(ctx)
		if err != nil {
			return nil, err
		}
		updates := make(chan jetstream.KeyValueEntry)
		go func() {
			defer close(updates)
			source, scanning := watcher.Updates(), true
			send := func(entry jetstream.KeyValueEntry) bool {
				select {
				case updates <- entry:
					return true
				case <-ctx.Done():
					return false
				}
			}
			for {
				select {
				case entry, open := <-source:
					switch {
					case !open:
						return
					case scanning:
						scanning = entry != nil
						if !send(entry) {
							return
						}
					default:
						l.behind <- entry
					}
				case entry := <-l.deliver:
					if !send(entry) {
						return
					}
				case <-ctx.Done():
					return
				}
			}
		}()
		return &forwardedWatcher{KeyWatcher: watcher, updates: updates}, nil
	}
}

type entryBehind struct {
	jetstream.KeyValueEntry
	behind uint64
}

func (e entryBehind) Delta() uint64 { return e.behind }

func TestWaitHorizonWaitsWhileANewerEntryOfAKeyTheCopyLacksIsBehindTheSequence(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
	putKeys(t, kv, "a")
	lag := newLaggingConsumer()
	into := newSeen()
	w := kvwatch.New("test cache", scripted(kv, lag.step()).handle(), into, kvwatch.WithStreamProbeInterval(0))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the first read's completion", w.Following)
	for _, key := range []string{"b", "c", "b"} {
		putKeys(t, kv, key)
	}
	var behind []jetstream.KeyValueEntry
	for range 3 {
		behind = append(behind, testwait.Receive(t, "the next entry the lagging consumer holds", lag.behind))
	}
	if keys := []string{behind[0].Key(), behind[1].Key(), behind[2].Key()}; !slices.Equal(keys, []string{"b", "c", "b"}) {
		t.Fatalf("the lagging consumer holds entries of %v, want b, c and b", keys)
	}
	at := kvwatch.Horizon{Stream: w.Horizon().Stream, Applied: behind[1].Revision()}

	lag.deliver <- entryBehind{behind[1], 1}
	eventually(t, "the copy to apply c", func() bool { return w.Horizon().Applied >= at.Applied })
	if into.has("b") {
		t.Fatal("the copy holds b before the lagging consumer delivered either of its entries")
	}
	ended, end := context.WithCancel(context.Background())
	end()
	if _, err := w.WaitHorizon(ended, at); !errors.Is(err, context.Canceled) {
		t.Fatalf("WaitHorizon(%+v) = %v once the copy applied c, sent with b's newer entry behind it in place of b's first one, which the stream"+
			" no longer holds; want it to wait, since the copy lacks b", at, err)
	}

	lag.deliver <- entryBehind{behind[2], 0}
	if _, err := w.WaitHorizon(testwait.Context(t), at); err != nil || !into.has("b") {
		t.Fatalf("WaitHorizon(%+v) = %v once the copy applied b's newer entry with nothing behind it, b in the copy %v; want nil with b in the copy",
			at, err, into.has("b"))
	}
}
