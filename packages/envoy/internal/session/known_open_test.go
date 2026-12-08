package session

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// knownTestWait gives a native NATS request the time left to the shared give-up. Under
// -timeout 0 it uses a day, as the bus tests' untilGiveUp does.
func knownTestWait(t *testing.T) time.Duration {
	t.Helper()
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return time.Until(end)
	}
	return 24 * time.Hour
}

// knownLookupWrite holds one real socket write before it reaches the server. Once the handshake
// is complete, a core publish reaches it through nats.go's flusher while holding the connection
// lock. A subsequent KeyValue cannot finish its version preflight or start its request timer.
type knownLookupWrite struct {
	net.Conn
	ctx     context.Context
	armed   atomic.Bool
	reached chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *knownLookupWrite) Dial(network, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(g.ctx, network, address)
	if err != nil {
		return nil, err
	}
	g.Conn = conn
	return g, nil
}

func (g *knownLookupWrite) Write(p []byte) (int, error) {
	if g.armed.CompareAndSwap(true, false) {
		close(g.reached)
		<-g.release
	}
	return g.Conn.Write(p)
}

func (g *knownLookupWrite) open() { g.once.Do(func() { close(g.release) }) }

func TestAKnownBucketLookupEndsOnItsOpenBudget(t *testing.T) {
	t.Run("a lookup held before its native timer", func(t *testing.T) {
		seed, public := testnats.User(t)
		grant := testnats.StartNkeyGranted(t, public, "known.open.probe")
		gate := &knownLookupWrite{
			ctx: testwait.Context(t), reached: make(chan struct{}), release: make(chan struct{}),
		}
		conn, err := testnats.ConnectSeed(t, grant.URL, seed,
			nats.Name(t.Name()), nats.SetCustomDialer(gate), nats.PingInterval(0))
		if err != nil {
			t.Fatalf("connect through the write gate: %v", err)
		}
		t.Cleanup(func() {
			gate.open()
			conn.Close()
		})
		gate.armed.Store(true)
		if err := conn.Publish("known.open.probe", []byte("hold the connection lock")); err != nil {
			t.Fatalf("publish the probe: %v", err)
		}
		testwait.Receive(t, "the probe write to hold the NATS connection lock", gate.reached)

		start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
		fake := clocktest.New(start)
		ctx, cancel := context.WithCancel(testwait.Context(t))
		answer := make(chan error, 1)
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, err := openKnownBucket(ctx, conn, fake, 1, KnownBucketOpenWait, knownBucketServeWait)
			answer <- err
		}()
		t.Cleanup(func() {
			cancel()
			gate.open()
			conn.Close()
			testwait.Receive(t, "the held bucket open to end after release", done)
		})

		armed := fake.AwaitArmed(t, "the first bucket lookup's budget", 1)
		if len(armed) != 1 || !armed[0].Equal(start.Add(KnownBucketOpenWait)) {
			t.Fatalf("the first bucket lookup armed deadlines %v, want only %s", armed, start.Add(KnownBucketOpenWait))
		}
		fake.Advance(KnownBucketOpenWait)
		if err := testwait.Receive(t, "the bucket lookup to end on its budget while the write remains held", answer); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the lookup ended with %v, want context.DeadlineExceeded before releasing the write", err)
		}
	})

	t.Run("a permitted lookup opens and creates its bucket", func(t *testing.T) {
		client := setupNATS(t)
		fake := clocktest.New(time.Now())
		wait := knownTestWait(t)
		known, err := OpenKnownSessions(testwait.Context(t), client.Conn,
			withKnownSessionOpenClock(fake), WithKnownSessionOpenWait(wait), WithKnownSessionServeWait(wait))
		if err != nil {
			t.Fatalf("open a permitted store: %v", err)
		}
		t.Cleanup(known.StopWatch)
		if err := known.WaitForCacheReady(testwait.Context(t)); err != nil {
			t.Fatalf("fill the permitted store's cache: %v", err)
		}
		if !known.Opened() {
			t.Fatal("the permitted bucket did not open")
		}
		if armed := fake.Armed(); len(armed) != 0 {
			t.Fatalf("the completed first lookup kept budget timers %v", armed)
		}
	})
}

func TestAnUnopenedKnownSessionStoreWaitsForNoCache(t *testing.T) {
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, "nothing.this.store.uses")
	conn, err := testnats.ConnectSeed(t, grant.URL, seed)
	if err != nil {
		t.Fatalf("connect as the user whose grant denies the bucket: %v", err)
	}
	t.Cleanup(conn.Close)
	// No retry may acquire repairMu before the test does, even when setup is delayed.
	retry := max(knownTestWait(t), 0) + time.Hour
	known, err := OpenKnownSessions(testwait.Context(t), conn,
		withKnownSessionRetry(retry, retry), withKnownSessionOpenClock(nil))
	if err != nil {
		t.Fatalf("open the store over its denied bucket: %v", err)
	}
	if known == nil {
		t.Fatal("the denied bucket returned no store")
	}
	t.Cleanup(known.StopWatch)
	if known.watch() != nil || known.Opened() {
		t.Fatal("the denied bucket has a watcher or reports open")
	}
	if err := known.repairMu.LockContext(testwait.Context(t)); err != nil {
		t.Fatalf("hold background repair: %v", err)
	}
	defer known.repairMu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var readyErr error
	testwait.Returns(t, "the unopened store's cache gate to return before cancellation or repair release", func() {
		readyErr = known.WaitForCacheReady(ctx)
	})
	if readyErr != nil {
		t.Fatalf("the unopened store's cache gate returned %v, want nil", readyErr)
	}
}

// heldKnownOpenLog keeps the successful-open record out of the captured output until the test
// observes readiness. This keeps the later log-presence wait independent of the readiness wait.
type heldKnownOpenLog struct {
	slog.Handler
	reached     chan struct{}
	release     chan struct{}
	once        sync.Once
	releaseOnce sync.Once
}

func (h *heldKnownOpenLog) Handle(ctx context.Context, record slog.Record) error {
	if strings.HasPrefix(record.Message, "the known-session bucket is open") {
		h.once.Do(func() { close(h.reached) })
		<-h.release
	}
	return h.Handler.Handle(ctx, record)
}

func (h *heldKnownOpenLog) open() { h.releaseOnce.Do(func() { close(h.release) }) }
