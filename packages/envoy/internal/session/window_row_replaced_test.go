package session

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type pausingKV struct {
	jetstream.KeyValue
	streams       jetstream.JetStream
	hold          int32
	calls         atomic.Int32
	made, release chan struct{}
	once          sync.Once
	consumer      string
}

func (p *pausingKV) names(ctx context.Context) ([]string, error) {
	stream, err := p.streams.Stream(ctx, "KV_"+p.Bucket())
	if err != nil {
		return nil, err
	}
	var names []string
	lister := stream.ConsumerNames(ctx)
	for name := range lister.Name() {
		names = append(names, name)
	}
	return names, lister.Err()
}

func (p *pausingKV) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	if p.calls.Add(1) != p.hold {
		return p.KeyValue.Watch(ctx, keys, opts...)
	}
	before, err := p.names(ctx)
	if err != nil {
		return nil, err
	}
	watcher, err := p.KeyValue.Watch(ctx, keys, opts...)
	if err != nil {
		return nil, err
	}
	after, err := p.names(ctx)
	if err != nil {
		return nil, err
	}
	for _, name := range after {
		if !slices.Contains(before, name) {
			p.consumer = name
		}
	}
	if _, err := p.streams.PauseConsumer(ctx, "KV_"+p.Bucket(), p.consumer, time.Now().Add(time.Hour)); err != nil {
		return nil, err
	}
	close(p.made)
	<-p.release
	return watcher, nil
}

type atCompletion struct {
	sessionCache
	key   string
	reads atomic.Int32
	held  atomic.Bool
}

func (c *atCompletion) CompleteRead(read kvwatch.Read) {
	c.sessionCache.CompleteRead(read)
	c.r.mu.RLock()
	_, held := c.r.cache.Get(c.key)
	c.r.mu.RUnlock()
	c.held.Store(held)
	c.reads.Add(1)
}

// The session cache completes its reads with its own code, so this holds for it what kvwatch's
// tests hold for their cache: a row written in a read's window, by each way that brings one into
// the copy, is there when the read completes, also where the record is replaced before the read's
// consumer has delivered it.
func TestTheSessionCopyKeepsAWindowRowReplacedBeforeItsDelivery(t *testing.T) {
	t.Parallel()
	const k, j = "ses_k", "ses_j"
	entry := func(title string) SessionEntry {
		return SessionEntry{SelfSubscribed: true, MachineID: "machine", Dir: "/test", Title: title}
	}
	for _, order := range []struct {
		name  string
		hold  int32
		write func(t *testing.T, r, other *SessionRegistry)
	}{
		{name: "registered through this copy", hold: 1, write: func(t *testing.T, r, _ *SessionRegistry) {
			if err := r.Put(k, entry("one")); err != nil {
				t.Fatalf("put: %v", err)
			}
		}},
		{name: "registered through another listener", hold: 1, write: func(t *testing.T, _, other *SessionRegistry) {
			if err := other.Put(k, entry("one")); err != nil {
				t.Fatalf("put: %v", err)
			}
		}},
		{name: "read through from the leader (Copy.Apply)", hold: 1, write: func(t *testing.T, r, other *SessionRegistry) {
			if err := other.Put(k, entry("one")); err != nil {
				t.Fatalf("put: %v", err)
			}
			if _, err := r.RefreshFromLeader(t.Context(), k); err != nil {
				t.Fatalf("refresh: %v", err)
			}
			if !holds(r, k) {
				t.Fatal("UNKNOWN: the refresh put no row in this copy")
			}
		}},
		{name: "delivered by the previous watcher", hold: 2, write: func(t *testing.T, r, other *SessionRegistry) {
			if err := other.Put(k, entry("one")); err != nil {
				t.Fatalf("put: %v", err)
			}
			testwait.Until(t, "the previous watcher's delivery", func() (bool, bool) { return holds(r, k), holds(r, k) })
		}},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			client := setupNATS(t)
			r, other := givenUpRegistry(t, client), givenUpRegistry(t, client)
			awaitFollowing(t, "the other listener's first read to complete", other.watch())
			awaitFollowing(t, "this listener's first read to complete", r.watch())
			r.watcher.End(testwait.Context(t))
			kv := r.watcher.KV()
			paused := &pausingKV{KeyValue: kv.WatchHandle(), streams: kv.Streams(), hold: order.hold, made: make(chan struct{}), release: make(chan struct{})}
			let := func() { paused.once.Do(func() { close(paused.release) }) }
			var idles atomic.Int32
			waits := &kvwatchtest.Waits{}
			cache := &atCompletion{sessionCache: sessionCache{r}, key: k}
			r.watcher = kvwatch.New("session registry", bus.NewKeyValue(kv.Legacy(), paused, kv.Streams()), cache,
				kvwatchtest.WithoutStreamProbe(), kvwatch.WithScheduledRead(time.Hour), kvwatch.WithAfterFunc(waits.After),
				kvwatch.WithScanIdleAfterFunc(func(time.Duration, func()) kvwatch.Timer { idles.Add(1); return &kvwatchtest.Wait{} }))
			t.Cleanup(r.StopWatch)
			t.Cleanup(let)
			r.watcher.Start()
			if order.hold == 2 {
				awaitFollowing(t, "the first read to complete", r.watch())
				go waits.Armed().Fire()
			}
			testwait.Receive(t, "the read's consumer to be made and paused", paused.made)
			completed, armed := cache.reads.Load(), idles.Load()

			order.write(t, r, other)
			if err := other.Put(j, entry("j")); err != nil {
				t.Fatalf("put j: %v", err)
			}
			let()
			testwait.Until(t, "the read to wait past its scan's end", func() (bool, bool) {
				ended := idles.Load() >= armed+2 || cache.reads.Load() != completed
				return ended, ended
			})
			if cache.reads.Load() != completed {
				t.Fatal("UNKNOWN: the read completed at its scan's end")
			}
			if err := other.Put(k, entry("two")); err != nil {
				t.Fatalf("put k again: %v", err)
			}
			if _, err := kv.Streams().ResumeConsumer(t.Context(), "KV_"+kv.Bucket(), paused.consumer); err != nil {
				t.Fatalf("resume: %v", err)
			}
			testwait.Until(t, "the read's completion", func() (bool, bool) {
				done := cache.reads.Load() != completed
				return done, done
			})
			if !cache.held.Load() {
				t.Fatalf("the completed read's session copy lacks %s, which the bucket held from its window write on", k)
			}
		})
	}
}

func holds(r *SessionRegistry, key string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, held := r.cache.Get(key)
	return held
}
