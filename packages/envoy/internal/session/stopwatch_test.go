package session

import (
	"context"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func openWatchedRegistry(t *testing.T, conn *natsgo.Conn) *SessionRegistry {
	t.Helper()
	registry, err := OpenSessionRegistry(t.Context(), conn, givenUpRegistryOptions(t)...)
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	cacheReady(t, "the session cache's first read to end", registry)
	return registry
}

// StopWatch runs in the listener's shutdown before the NATS drain and outside its deadline, so it
// makes no request of the server: with the server unresponsive it still returns at once. The row
// holds nats.go's connection lock as a write that cannot finish while the server does not answer
// holds it (testnats.HandshakeHold.HoldWriteLock, which freezes the hold and takes the lock
// itself), so a request, any other write StopWatch made, and any read of the connection's state
// (Status, IsConnected) would wait for that lock and never return while it is held: StopWatch
// returning while the lock is still held is the claim, however long a loaded machine takes to run
// it. The client's write deadline is the test's give-up (bus.WithWriteDeadline), so nats.go gives up
// no write that the frozen hold blocks before the test gives up.
//
// That the lock was held throughout is shown by a read of the connection's status begun before
// StopWatch and still unanswered once StopWatch has returned: a read that answered says the lock
// was free at some point, and the row is then no evidence either way. HoldWriteLock returns once it
// holds the lock, which no reading of how long nats.go takes decides, so a correct StopWatch never
// fails that guard. A read that has not answered is waiting for the lock, with one exception the
// row cannot see: a read whose goroutine has signalled but not yet asked for the status when
// StopWatch returns.
func TestStopWatchMakesNoRequestOfTheServer(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, uri)
	testnats.Connect(t, hold.URL()).Close()
	conn := bustest.Client(t, hold.URL(),
		bus.WithRequestWait(untilGiveUp(t)),
		bus.WithBucketReadTimeout(untilGiveUp(t)),
		bus.WithStartHangGuard(untilGiveUp(t)),
		bus.WithWriteDeadline(untilGiveUp(t))).Conn
	registry := openWatchedRegistry(t, bustest.Fixture(conn))
	if err := registry.watch().WaitFollowing(testwait.Context(t)); err != nil {
		t.Fatalf("inconclusive: the registry's watcher does not follow its bucket (%v), so StopWatch has no watch to stop", err)
	}

	hold.HoldWriteLock(t, conn)
	reading := make(chan struct{})
	read := make(chan natsgo.Status, 1)
	go func() {
		close(reading)
		read <- conn.Status()
	}()
	testwait.Receive(t, "the read of the connection's status to begin", reading)
	testwait.Returns(t, "StopWatch to return while the connection's lock is held", registry.StopWatch)
	select {
	case status := <-read:
		t.Fatalf("inconclusive: the read of the connection's status begun before StopWatch answered %v before StopWatch had returned, so the connection's lock was free while StopWatch ran", status)
	default:
	}
}

type consumeNoting struct {
	jetstream.KeyValue
	ids chan uint64
}

func (kv consumeNoting) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := kv.KeyValue.Watch(ctx, keys, opts...)
	if err != nil {
		return nil, err
	}
	return &consumeNotingWatcher{KeyWatcher: watcher, ids: kv.ids}, nil
}

type consumeNotingWatcher struct {
	jetstream.KeyWatcher
	ids  chan uint64
	once sync.Once
}

func (w *consumeNotingWatcher) Updates() <-chan jetstream.KeyValueEntry {
	w.once.Do(func() {
		select {
		case w.ids <- goroutinetest.ID():
		default:
		}
	})
	return w.KeyWatcher.Updates()
}

// StopWatch is final: a Rewatch after it, from a recovery's reconnect hook or a self-health rebuild
// still running at shutdown, arms no watcher, so the drain that follows ends nothing the registry
// still expects.
//
// The registry's watcher is built again with every wait it arms on a fake clock nothing moves, so a
// watch installed after the stop shows as an arm the moment Rewatch returns. The stopped watcher's
// consume still runs until the drain closes its updates, and its end work (kvwatch's closed) runs
// on that goroutine, so the row reads the watcher's error only once that goroutine has returned.
func TestStopWatchIsFinal(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client := bustest.Client(t, uri, bus.WithRequestWait(untilGiveUp(t)), bus.WithBucketReadTimeout(untilGiveUp(t)), bus.WithStartHangGuard(untilGiveUp(t)))
	registry := openWatchedRegistry(t, bustest.Fixture(client.Conn))

	timers := clocktest.New(time.Now())
	after := func(d time.Duration, f func()) kvwatch.Timer { return timers.AfterFunc(d, f) }
	consumes := make(chan uint64, 1)
	base := registry.watch().KV()
	streams, err := newJetStreamUntilGiveUp(t, client.Conn)
	if err != nil {
		t.Fatalf("open the rebuilt watcher's jetstream handle: %v", err)
	}
	watch, err := streams.KeyValue(testwait.Context(t), bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the rebuilt watcher's bucket handle: %v", err)
	}
	rebuildWatcher(t, registry, bus.NewKeyValue(base.Legacy(), consumeNoting{KeyValue: watch, ids: consumes}, streams),
		sessionCache{registry}, kvwatch.WithAfterFunc(after), kvwatch.WithScanIdleAfterFunc(after))
	consume := testwait.Receive(t, "the rebuilt watcher's consume to read its updates", consumes)

	registry.StopWatch()
	if armed := timers.Armed(); len(armed) != 0 {
		t.Fatalf("StopWatch left %d waits armed: %v", len(armed), armed)
	}
	arms := timers.Arms()
	_, stoppedEpoch := registry.watcher.Handle()
	if err := registry.Rewatch(context.Background(), client.Conn); err != nil {
		t.Fatalf("Rewatch after StopWatch: %v", err)
	}
	if _, now := registry.watcher.Handle(); now != stoppedEpoch {
		t.Fatalf("Rewatch changed the bucket epoch after StopWatch: %d -> %d", stoppedEpoch, now)
	}
	requireNoWatch := func(when string) {
		t.Helper()
		if got, armed := timers.Arms(), timers.Armed(); got != arms || len(armed) != 0 {
			t.Fatalf("Rewatch after StopWatch armed %d waits %s, %d of them pending: it installed a watcher", got-arms, when, len(armed))
		}
	}
	requireNoWatch("before the drain")
	if !goroutinetest.Live(consume) {
		t.Fatal("the stopped watcher's consume returned before the drain, so its end after the drain is not observed")
	}
	if err := client.Drain(untilGiveUp(t)); err != nil {
		t.Fatalf("drain: %v", err)
	}
	testwait.Until(t, "the stopped watcher's consume to return once the drain closed its updates", func() (bool, bool) {
		live := goroutinetest.Live(consume)
		return live, !live
	})
	if err := registry.WatchErr(); err != nil {
		t.Fatalf("the registry reports a failed watcher after StopWatch: %v", err)
	}
	requireNoWatch("by the end of the drain")
}

type lockedWriter = logtest.Buffer
