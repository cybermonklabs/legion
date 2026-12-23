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
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// openWatchedRegistry opens a session registry on conn with the registry fixture's options
// (givenUpRegistryOptions), whose KV watcher has finished its initial scan. conn is a fixture's
// (bustest.Fixture), so the registry creates the session bucket it finds missing.
func openWatchedRegistry(t *testing.T, conn *natsgo.Conn) *SessionRegistry {
	t.Helper()
	registry, err := OpenSessionRegistry(t.Context(), conn, givenUpRegistryOptions(t)...)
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
	// A registry with no watcher reading its bucket has nothing for StopWatch to stop, and would
	// pass the row with any StopWatch. The wait ends at once on the watcher's terminal error.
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
	waitClosed(t, reading, "the read of the connection's status to begin")
	testwait.Returns(t, "StopWatch to return while the connection's lock is held", registry.StopWatch)
	select {
	case status := <-read:
		t.Fatalf("inconclusive: the read of the connection's status begun before StopWatch answered %v before StopWatch had returned, so the connection's lock was free while StopWatch ran", status)
	default:
	}
}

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
//nolint:paralleltest // logtest.SetDefault captures errors from every source, including internal/bus.
func TestStopWatchIsFinal(t *testing.T) {
	_, uri := testnats.Start(t)
	client := bustest.Client(t, uri, bus.WithRequestWait(untilGiveUp(t)), bus.WithBucketReadTimeout(untilGiveUp(t)), bus.WithStartHangGuard(untilGiveUp(t)))
	registry := openWatchedRegistry(t, bustest.Fixture(client.Conn))

	var logs lockedWriter
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))

	registry.StopWatch()
	if err := registry.Rewatch(testwait.Context(t), client.Conn); err != nil {
		t.Fatalf("Rewatch after StopWatch: %v", err)
	}
	if err := client.Drain(untilGiveUp(t)); err != nil {
		t.Fatalf("drain: %v", err)
	}
	// A span of time that is the test's subject: the window after the drain in which a watcher armed
	// after the stop would log. No event marks the moment after which an ERROR could no longer come:
	// under the claim no watcher exists to log one, and the watcher StopWatch retired, which the same
	// drain ends, reports its end to nothing this package can read. So this settle stays a fixed
	// span; a machine slower than it can only pass the checks below falsely, never fail them.
	time.Sleep(500 * time.Millisecond)

	if err := registry.WatchErr(); err != nil {
		t.Fatalf("the registry reports a failed watcher after StopWatch: %v", err)
	}
	if strings.Contains(logs.String(), "level=ERROR") {
		t.Fatalf("a watcher armed after StopWatch logged an error when the drain ended it:\n%s", logs.String())
	}
}

type lockedWriter = logtest.Buffer
