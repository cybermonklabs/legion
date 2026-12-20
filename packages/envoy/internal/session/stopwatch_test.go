package session

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// openWatchedRegistry opens a session registry on conn whose KV watcher has finished its initial
// scan. conn is a fixture's (bustest.Fixture), so the registry creates the session bucket it finds
// missing.
func openWatchedRegistry(t *testing.T, conn *natsgo.Conn) *SessionRegistry {
	t.Helper()
	registry, err := OpenSessionRegistry(t.Context(), conn, WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	cacheReady(t, registry)
	return registry
}

// StopWatch runs in the listener's shutdown before the NATS drain and outside its deadline, so it
// makes no request of the server: with the server unresponsive it still returns at once. The row
// holds nats.go's connection lock as a write that cannot finish while the server does not answer
// holds it (testnats.HandshakeHold.HoldWriteLock, which freezes the hold and takes the lock
// itself), so a request, any other write StopWatch made, and any read of the connection's state
// (Status, IsConnected) would wait for that lock and never return while it is held: StopWatch
// returning while the lock is still held is the claim, however long a loaded machine takes to run
// it. The connection sets no flusher timeout (natsgo.FlusherTimeout(0)), so nats.go never gives
// up a write that the frozen hold blocks.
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
	// The first connection waits for JetStream to answer through the hold (testnats.Connect).
	testnats.Connect(t, hold.URL()).Close()
	// This connection's dial and handshake wait until the test's give-up (untilGiveUp), not
	// nats.go's own two seconds (natsgo.Timeout).
	conn, err := natsgo.Connect(hold.URL(), natsgo.FlusherTimeout(0), natsgo.Timeout(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(conn.Close)
	registry := openWatchedRegistry(t, bustest.Fixture(conn))

	hold.HoldWriteLock(t, conn)
	reading := make(chan struct{})
	read := make(chan natsgo.Status, 1)
	go func() {
		close(reading)
		read <- conn.Status()
	}()
	waitClosed(t, reading, "the read of the connection's status to begin")
	testwait.Returns(t, "StopWatch to return while the connection's lock is held", registry.StopWatch)
	select {
	case status := <-read:
		t.Fatalf("inconclusive: the read of the connection's status begun before StopWatch answered %v before StopWatch had returned, so the connection's lock was free while StopWatch ran", status)
	default:
	}
}

// finalStopWatcher names the watcher TestStopWatchIsFinal builds in place of the registry's own,
// and with it every line that watcher logs.
const finalStopWatcher = "session registry final-stop"

// consumeNoting is a bucket's jetstream handle whose watches hand their updates on as they are, and
// whose watchers send, on ids, the id of the goroutine that first reads their updates: a watcher's
// consume, which reads them until they close.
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
// still expects and logs no error.
//
// The registry's watcher is built again with every wait it arms on a fake clock nothing moves, so a
// watch installed after the stop shows as an arm the moment Rewatch returns. The stopped watcher's
// consume still runs until the drain closes its updates, and its end work (kvwatch's closed) runs
// on that goroutine, so the row reads the watcher's error and the log only once that goroutine has
// returned.
func TestStopWatchIsFinal(t *testing.T) {
	// Not parallel: logtest.SetDefault captures errors from every source, including internal/bus.
	_, uri := testnats.Start(t)
	conn := bustest.Connect(t, uri)
	registry := openWatchedRegistry(t, conn)

	timers := clocktest.New(time.Now())
	after := func(d time.Duration, f func()) kvwatch.Timer { return timers.AfterFunc(d, f) }
	consumes := make(chan uint64, 1)
	registry.mu.RLock()
	previous := registry.watcher
	registry.mu.RUnlock()
	base := previous.KV()
	previous.End(testwait.Context(t))
	// The rebuilt watcher's handles wait until the test's give-up, not nats.go's own five seconds:
	// the jetstream handle's requests with no deadline of their own, the bucket open below among
	// them (jetstream.WithDefaultTimeout), and each watch's consumer create (createWithin).
	streams, err := jetstream.New(conn, jetstream.WithDefaultTimeout(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the rebuilt watcher's jetstream handle: %v", err)
	}
	watch, err := streams.KeyValue(testwait.Context(t), bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the rebuilt watcher's bucket handle: %v", err)
	}
	rebuilt := kvwatch.New(finalStopWatcher, bus.NewKeyValue(base.Legacy(), consumeNoting{KeyValue: createWithin{KeyValue: watch, wait: untilGiveUp(t)}, ids: consumes}, streams),
		sessionCache{registry}, kvwatch.WithAfterFunc(after), kvwatch.WithScanIdleAfterFunc(after))
	registry.mu.Lock()
	registry.watcher = rebuilt
	registry.mu.Unlock()
	rebuilt.Start()
	cacheReady(t, registry)
	consume := testwait.Receive(t, "the rebuilt watcher's consume to read its updates", consumes)

	var logs lockedWriter
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))

	registry.StopWatch()
	if armed := timers.Armed(); len(armed) != 0 {
		t.Fatalf("StopWatch left %d waits armed: %v", len(armed), armed)
	}
	arms := timers.Arms()
	if err := registry.Rewatch(context.Background(), conn); err != nil {
		t.Fatalf("Rewatch after StopWatch: %v", err)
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
	if err := conn.Drain(); err != nil {
		t.Fatalf("drain: %v", err)
	}
	testwait.Until(t, "the NATS connection to close after drain", func() (bool, bool) {
		closed := conn.IsClosed()
		return closed, closed
	})
	testwait.Until(t, "the stopped watcher's consume to return once the drain closed its updates", func() (bool, bool) {
		live := goroutinetest.Live(consume)
		return live, !live
	})

	if err := registry.WatchErr(); err != nil {
		t.Fatalf("the registry reports a failed watcher after StopWatch: %v", err)
	}
	if strings.Contains(logs.String(), "level=ERROR") {
		t.Fatalf("a watcher armed after StopWatch logged an error when the drain ended it:\n%s", logs.String())
	}
	requireNoWatch("by the end of the drain")
}

type lockedWriter = logtest.Buffer

// createWithin is a bucket's jetstream handle whose watches' consumer creates wait until wait, not
// nats.go's own five seconds. jetstream's Watch sends the create through a push context that no
// jetstream option reaches (jetstream/kv.go:891-903), which bounds a create whose context shows no
// deadline by its own five seconds (jsm.go:1844-1846), and it ends the watch's subscription when
// that context ends (js.go:2072-2077). So, as bus's watchWithin does for a handle opened with a
// wait of its own, the create's context shows a deadline (clock.WithShownDeadline), so nats.go adds
// no wait of its own, and ends at wait only while the create is in flight: once the create has
// answered, the watch lives until ctx ends.
type createWithin struct {
	jetstream.KeyValue
	wait time.Duration
}

func (kv createWithin) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	life, end := context.WithCancel(ctx)
	guard := time.AfterFunc(kv.wait, end)
	shown, _ := clock.WithShownDeadline(life) // the view arms nothing, so its function releases nothing
	watcher, err := kv.KeyValue.Watch(shown, keys, opts...)
	answered := guard.Stop()
	if answered && err == nil {
		return watcher, nil
	}
	end()
	if answered {
		return nil, err
	}
	if err == nil {
		// The wait ended as the create answered, and the watch's context with it.
		_ = watcher.Stop()
	}
	return nil, context.DeadlineExceeded
}
