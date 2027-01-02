package health

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/listener/healthtest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func noReread() {}

func TestCheckSelfHealth_ClosedConnReturnsError(t *testing.T) {
	t.Parallel()
	client := parttest.OwningClient(t)
	caches := Caches(healthtest.OpenReadyCIStore(t, client), nil)
	if err := checkSelfHealth(caches, noReread); err != nil {
		t.Fatalf("control: the probe of a live CI store answered %v, want no error", err)
	}
	bustest.Close(t, client)
	if err := checkSelfHealth(caches, noReread); err == nil {
		t.Fatal("the probe of a CI store whose connection closed passed")
	}
}

func TestRunSelfHealthMonitor_LeavesAMissingBucketToTheOperator(t *testing.T) {
	t.Parallel()
	client := parttest.OwningClient(t)
	ci := healthtest.OpenReadyCIStore(t, client)
	if err := client.JS().DeleteKeyValue(bus.CIStateBucket); err != nil {
		t.Fatalf("delete the CI bucket: %v", err)
	}

	missing := &MissingBuckets{}
	caches := Caches(ci, missing)
	logger := logging.NewWithWriter("test", &cmdtest.LockedBuffer{})
	var rebuilds, probes atomic.Int32
	var last atomic.Pointer[error]
	clk := clocktest.New(time.Now())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan string, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runSelfHealthMonitor(ctx, clk, logger,
			func() error {
				err := probeSelfHealth(ctx, logger, client.JS(), []string{bus.CIStateBucket}, missing, caches)
				last.Store(&err)
				probes.Add(1)
				return err
			},
			func(err error) bool { return isUnrecoverableSelfHealthFailure(err, client, caches) },
			client.Connected,
			func() error {
				rebuilds.Add(1)
				return rewatchListenerKVWatchers(ctx, client.Connection(), caches)
			},
			func() { ended <- "terminated" },
			monitorTestInterval,
			3,
		)
	}()
	testwait.Until(t, "ten self-health probes with the CI bucket missing", func() (int32, bool) {
		armed := clk.Armed()
		select {
		case <-ended:
			t.Fatalf("the monitor restarted the listener over a missing bucket after %d probes and %d rebuilds", probes.Load(), rebuilds.Load())
		default:
		}
		count := probes.Load()
		if len(armed) != 0 {
			if count >= 10 {
				return count, true
			}
			clk.Set(armed[0])
		}
		return count, false
	})
	cancel()
	testwait.Receive(t, "the monitor to return after its cancel", done)
	if got := rebuilds.Load(); got != 0 {
		t.Fatalf("rebuilds = %d over %d probes, want 0: no rebuild brings a bucket back", got, probes.Load())
	}
	var missingErr *bucketsMissingError
	if err := *last.Load(); !errors.As(err, &missingErr) || !slices.Equal(missingErr.buckets, []string{bus.CIStateBucket}) {
		t.Fatalf("the last probe answered %v, want bucketsMissingError naming [%s]", err, bus.CIStateBucket)
	}
}

func TestRunSelfHealthMonitor_ResetsTheRestartCountWhenARepairLeavesOnlyAMissingBucket(t *testing.T) {
	t.Parallel()
	stuck := errors.New("CI KV watcher stopped")
	var probes atomic.Int32
	clk := clocktest.New(time.Now())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan string, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runSelfHealthMonitor(ctx, clk, logging.NewWithWriter("test", &cmdtest.LockedBuffer{}),
			func() error {
				if probes.Add(1)%2 == 1 {
					return stuck
				}
				return &bucketsMissingError{buckets: []string{bus.CIStateBucket}}
			},
			func(err error) bool { return errors.Is(err, stuck) },
			func() bool { return true },
			func() error { return nil },
			func() { ended <- "terminated" },
			monitorTestInterval,
			3,
		)
	}()
	testwait.Until(t, "five ticks whose rebuild leaves only a missing bucket", func() (int32, bool) {
		armed := clk.Armed()
		select {
		case <-ended:
			t.Fatalf("the monitor restarted the listener after %d probes, each rebuild of which left only a missing bucket", probes.Load())
		default:
		}
		count := probes.Load()
		if len(armed) != 0 {
			if count >= 10 {
				return count, true
			}
			clk.Set(armed[0])
		}
		return count, false
	})
	cancel()
	testwait.Receive(t, "the monitor to return after its cancel", done)
}

type unreadRewatch struct {
	kvCache
	failed chan<- struct{}
}

func (c unreadRewatch) Rewatch(context.Context, *natsgo.Conn) error {
	select {
	case c.failed <- struct{}{}:
	default:
	}
	return errors.New("the test refused this Rewatch")
}

func TestACacheLeftOnAReplacedConnectionIsStillRebuiltBySelfHealth(t *testing.T) {
	t.Parallel()
	client := parttest.OwningClient(t)
	ci := healthtest.OpenReadyCIStore(t, client)
	caches := Caches(ci, nil)
	failed := make(chan struct{}, 1)
	FollowConnection(client, []Cache{{name: "CI", cache: unreadRewatch{kvCache: ci, failed: failed}}})
	old := client.Connection()
	old.Close()
	testwait.Receive(t, "the reconnect hook to run its refused Rewatch on the client's new connection", failed)
	if client.Connection() == old || !client.Connected() {
		t.Fatal("the reconnect hook ran with the client not yet on a new connection")
	}
	var probeErr error
	testwait.Until(t, "the self-health probe to fail", func() (string, bool) {
		probeErr = checkSelfHealth(caches, noReread)
		return fmt.Sprint(probeErr), probeErr != nil
	})
	if errors.Is(probeErr, natsgo.ErrConnectionClosed) {
		t.Fatalf("the probe of a cache left on the closed connection answered %v; the monitor must find the fault without nats.ErrConnectionClosed", probeErr)
	}
	if !isUnrecoverableSelfHealthFailure(probeErr, client, caches) {
		t.Fatalf("the monitor reads %v, a cache left on the replaced connection, as transient, want a rebuild", probeErr)
	}
	monitorUntilRecovered(t, "the cache the reconnect left on the closed connection",
		func() error { return checkSelfHealth(caches, noReread) },
		func(err error) bool { return isUnrecoverableSelfHealthFailure(err, client, caches) },
		client.Connected,
		func() error { return rewatchListenerKVWatchers(testwait.Context(t), client.Connection(), caches) },
	)
	testwait.Eventually(t, "the CI cache to serve on the client's connection", ci.CacheServable)
}

type watcherWaits struct {
	mu   sync.Mutex
	kept []*watcherWait
}

type watcherWait struct {
	delay   time.Duration
	run     func()
	stopped atomic.Bool
}

func (w *watcherWait) Stop() bool { return !w.stopped.Swap(true) }

func (h *watcherWaits) after(d time.Duration, f func()) kvwatch.Timer {
	h.mu.Lock()
	defer h.mu.Unlock()
	wait := &watcherWait{delay: d, run: f}
	h.kept = append(h.kept, wait)
	return wait
}

func (h *watcherWaits) fire(t *testing.T, d time.Duration) {
	t.Helper()
	var armed *watcherWait
	testwait.Until(t, fmt.Sprintf("the watcher to arm a wait of %s", d), func() (string, bool) {
		h.mu.Lock()
		defer h.mu.Unlock()
		armed = nil
		for _, wait := range h.kept {
			if wait.delay == d && !wait.stopped.Load() {
				armed = wait
			}
		}
		return fmt.Sprintf("%d waits kept", len(h.kept)), armed != nil
	})
	armed.run()
}

func TestSelfHealthRebuildsACIWatcherThatEndedWhileConnected(t *testing.T) {
	t.Parallel()
	const probeEvery = 2 * time.Second
	client := parttest.OwningClient(t)
	ci := healthtest.OpenReadyCIStore(t, client)
	waits := &watcherWaits{}
	watcher := replaceCIWatcher(t, ci, func(kv jetstream.KeyValue) jetstream.KeyValue { return kv },
		kvwatch.WithStreamProbeEvery(probeEvery), kvwatch.WithAfterFunc(waits.after))
	kvwatchtest.AwaitFollowing(t, "the CI copy's first read", watcher)
	first := watcher.Epoch()
	caches := Caches(ci, nil)

	js := client.JS()
	if err := js.DeleteKeyValue(bus.CIStateBucket); err != nil {
		t.Fatalf("delete the CI bucket: %v", err)
	}
	testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, Replicas: 1, Storage: natsgo.FileStorage, TTL: bus.CIStateBucketMaxAge})
	waits.fire(t, probeEvery)
	if ci.NeedsRead() {
		t.Fatal("with its probe's re-read of the recreated bucket due, the CI copy reads as needing a read, which the self-health probe reports without the watcher's end")
	}
	probe := func() error { return checkSelfHealth(caches, noReread) }
	err := probe()
	if err == nil {
		t.Fatal("the self-health probe passed with the CI bucket recreated under its watcher, want the watcher's end")
	}
	if !isUnrecoverableSelfHealthFailure(err, client, caches) {
		t.Fatalf("the monitor reads the CI watcher's end (%v) as transient with NATS connected, want a rebuild", err)
	}

	monitorUntilRecovered(t, "the CI watcher", probe,
		func(err error) bool { return isUnrecoverableSelfHealthFailure(err, client, caches) },
		client.Connected,
		func() error { return rewatchListenerKVWatchers(context.Background(), client.Connection(), caches) },
	)
	kvwatchtest.AwaitFollowing(t, "the rebuilt CI copy", watcher)
	if watcher.Epoch() == first {
		t.Fatal("the rebuilt CI copy follows the bucket that was deleted")
	}
}
