package store

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var registryClockStart = time.Date(2026, time.November, 22, 9, 0, 0, 0, time.UTC)

func TestALoopEndsWithItsContextOnlyAfterItsPassInFlight(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		entered := make(chan struct{})
		release := make(chan struct{})
		var released sync.Once
		releasePass := func() { released.Do(func() { close(release) }) }
		defer releasePass()
		var passes atomic.Int32
		done := everyInterval(ctx, clock.Real(), time.Millisecond, func() {
			if passes.Add(1) == 1 {
				close(entered)
				<-release
			}
		})
		testwait.Receive(t, "the loop's first pass", entered)
		cancel()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("the loop reported done with its pass still running")
		default:
		}
		releasePass()
		testwait.Receive(t, "the loop's end once its pass returned", done)
		if got := passes.Load(); got != 1 {
			t.Fatalf("the loop ran %d passes, want none after its context ended", got)
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestTheMarkerCollectorDeletesItsScansConsumerBeforeItEnds(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	registry := openRegistry(t, conn)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	consumers := func() int {
		count := 0
		for range js.ConsumerNames("KV_" + bus.InterestBucket) {
			count++
		}
		return count
	}
	if got := consumers(); got != 1 {
		t.Fatalf("the interest bucket has %d consumers before the collector, want the cache watcher's one", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := registry.StartInterestMarkerCollector(ctx, func() natsgo.JetStreamContext { return js }, time.Hour)
	cancel()
	testwait.Receive(t, "the collector's end after its context ended", done)
	if got := consumers(); got != 1 {
		t.Fatalf("the interest bucket has %d consumers after the collector ended, want the cache watcher's one", got)
	}
}

func TestTheMarkerCollectorWaitsForItsScansHeldStopBeforeItEnds(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		interests := newHeldStopBucket(t, bus.InterestBucket)
		defer interests.end()
		timers := clocktest.New(registryClockStart)
		registry := &Registry{
			log:    slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelDebug})),
			now:    timers.Now,
			timers: timers,
		}
		registry.watcher = kvwatch.New("interest registry", interests.kv, interestCache{registry})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		done := registry.StartInterestMarkerCollector(ctx, func() natsgo.JetStreamContext { return nil }, time.Hour)
		endsAfterTheHeldStop(t, interests, "the interest marker collector", done, "the listener drains NATS once it is done")
	})
}

func TestTheRoleClaimReaperWaitsForItsScansHeldStopBeforeItEnds(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		roles := newHeldStopBucket(t, bus.RoleClaimBucket)
		defer roles.end()
		timers := clocktest.New(registryClockStart)
		registry := &Registry{
			roleKV: roles.kv,
			log:    slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelDebug})),
			now:    timers.Now,
			timers: timers,
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		const interval = time.Minute
		done := registry.StartRoleClaimReaper(ctx, func(string) bool { return true }, interval, time.Hour, time.Hour)
		timers.AwaitArmedAt(t, "the role claim reaper's first tick", registryClockStart.Add(interval))
		timers.Advance(interval)
		testwait.Receive(t, "the reaper's scan to stop its watch", roles.entered)
		cancel()
		endsAfterTheHeldStop(t, roles, "the role claim reaper", done, "the listener drains NATS once it is done")
	})
}

func TestARaiseOfTheHolderEpochsWaitsForItsScansHeldStop(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		roles := newHeldStopBucket(t, bus.RoleClaimBucket)
		defer roles.end()
		timers := clocktest.New(registryClockStart)
		registry := &Registry{roleKV: roles.kv, log: slog.New(slog.DiscardHandler), now: timers.Now, timers: timers}
		answered := make(chan error, 1)
		go func() {
			_, err := registry.RaiseHolderEpochs(context.Background())
			answered <- err
		}()
		if err := endsAfterTheHeldStop(t, roles, "the raise", answered, "raise-holder-epochs closes its client once it returns"); err != nil {
			t.Fatalf("raise the holder epochs of a bucket with no claim: %v", err)
		}
	})
}

func endsAfterTheHeldStop[T any](t testing.TB, bucket *heldStopBucket, what string, ended <-chan T, then string) T {
	t.Helper()
	testwait.Receive(t, "the scan of "+what+" to stop its watch", bucket.entered)
	synctest.Wait()
	select {
	case <-ended:
		t.Fatalf("%s ended while its scan's Stop was still held: %s, so the scan's consumer delete would meet a client that drains or is closed", what, then)
	default:
	}
	bucket.releaseStop()
	answer := testwait.Receive(t, "the end of "+what+" once its scan's Stop was released", ended)
	if !bucket.returned.Load() {
		t.Fatalf("%s ended before its scan's Stop returned", what)
	}
	return answer
}

type heldStopBucket struct {
	kv   bus.KeyValue
	conn *natsgo.Conn

	entered   chan struct{}
	entering  sync.Once
	release   chan struct{}
	releasing sync.Once
	returned  atomic.Bool
}

func newHeldStopBucket(t testing.TB, bucket string) *heldStopBucket {
	t.Helper()
	conn, err := natsgo.Connect(natsgo.DefaultURL, natsgo.InProcessServer(emptyKeyList(bucket)), natsgo.NoReconnect(), natsgo.Name(t.Name()))
	if err != nil {
		t.Fatalf("connect to the stand-in of bucket %s: %v", bucket, err)
	}
	held := &heldStopBucket{conn: conn, entered: make(chan struct{}), release: make(chan struct{})}
	held.kv = bus.NewKeyValue(bucketNamed{name: bucket}, heldStopWatch{bucket: held}, emptyStreams{conn: conn, stream: emptyStream{name: "KV_" + bucket}})
	return held
}

func (b *heldStopBucket) releaseStop() { b.releasing.Do(func() { close(b.release) }) }

func (b *heldStopBucket) end() {
	b.releaseStop()
	b.conn.Close()
}

type bucketNamed struct {
	natsgo.KeyValue

	name string
}

func (b bucketNamed) Bucket() string { return b.name }

type emptyStreams struct {
	jetstream.JetStream

	conn   *natsgo.Conn
	stream emptyStream
}

func (s emptyStreams) Conn() *natsgo.Conn { return s.conn }

func (s emptyStreams) Stream(_ context.Context, name string) (jetstream.Stream, error) {
	if name != s.stream.name {
		return nil, jetstream.ErrStreamNotFound
	}
	return s.stream, nil
}

type emptyStream struct {
	jetstream.Stream

	name string
}

func (s emptyStream) CachedInfo() *jetstream.StreamInfo {
	return &jetstream.StreamInfo{Config: jetstream.StreamConfig{Name: s.name}, Created: registryClockStart}
}

type heldStopWatch struct {
	jetstream.KeyValue

	bucket *heldStopBucket
}

func (k heldStopWatch) Watch(context.Context, string, ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	updates := make(chan jetstream.KeyValueEntry, 1)
	updates <- nil
	return &heldStopWatcher{bucket: k.bucket, updates: updates}, nil
}

type heldStopWatcher struct {
	bucket  *heldStopBucket
	updates chan jetstream.KeyValueEntry
	closing sync.Once
}

func (w *heldStopWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.updates }

func (w *heldStopWatcher) Stop() error {
	w.bucket.entering.Do(func() { close(w.bucket.entered) })
	<-w.bucket.release
	w.closing.Do(func() { close(w.updates) })
	w.bucket.returned.Store(true)
	return nil
}

func emptyKeyList(bucket string) *testnats.PipeServer {
	return testnats.NewPipeServer(func(subject string) (string, bool) {
		if subject == "$JS.API.STREAM.INFO.KV_"+bucket {
			return `{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":"KV_` + bucket + `"},"total":0,"state":{"messages":0,"first_seq":0,"last_seq":0},"cluster":{"leader":"stand-in"}}`, true
		}
		return `{"error":{"code":503,"description":"the stand-in answers only the list of the bucket's keys"}}`, true
	})
}
