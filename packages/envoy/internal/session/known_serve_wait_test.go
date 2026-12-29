package session

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const rowServeWait = 7 * time.Minute

func openServing(t *testing.T, conn *natsgo.Conn) *KnownSessions {
	t.Helper()
	logs := &logtest.Buffer{}
	known := openKnownOn(t, conn, stillNow(), WithKnownSessionServeWait(rowServeWait),
		WithKnownSessionLogger(slog.New(slog.NewTextHandler(logs, nil))))
	requireKnownBucket(t, known, logs)
	return known
}

func requireServeWait(t *testing.T, what string, kv bus.KeyValue) {
	t.Helper()
	if got := kv.Streams().Options().DefaultTimeout; got != rowServeWait {
		t.Fatalf("%s: the jetstream handle's default timeout is %s, want the store's serve wait, %s", what, got, rowServeWait)
	}
	if got := kv.DefaultWait(); got != rowServeWait {
		t.Fatalf("%s: the handle's wait is %s, want the store's serve wait, %s", what, got, rowServeWait)
	}
}

// If this test fails because it is brittle, delete it.
func TestAKnownSessionStoresServeWaitIsItsHandlesDefaultTimeoutBeforeAndAfterItsWatcherMoves(t *testing.T) {
	t.Parallel()
	if got := knownSessionsDefaults().serveWait; got != knownBucketServeWait {
		t.Fatalf("a store opened with no serve wait of its own waits %s, want knownBucketServeWait, %s", got, knownBucketServeWait)
	}
	_, uri := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	conn := bustest.Fixture(bustest.HeldClient(t, uri).Connection())
	known := openServing(t, conn)
	if got := known.watch().RequestWait(); got != rowServeWait {
		t.Fatalf("the store's watcher opens its moved legacy handle with a MaxWait of %s, want the store's serve wait, %s", got, rowServeWait)
	}
	requireServeWait(t, "the store's handle", known.watch().KV())
	if err := known.watch().Rewatch(testwait.Context(t), conn); err != nil {
		t.Fatalf("move the store's watcher: %v", err)
	}
	if err := known.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("the moved watcher's first read: %v", err)
	}
	requireServeWait(t, "after the watcher's move, the store's handle", known.watch().KV())
}

type createRig struct {
	srv   *testnats.Server
	clock *clocktest.Fake
	known *KnownSessions
}

func newCreateRig(t *testing.T) createRig {
	t.Helper()
	srv, uri := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	clock := clocktest.New(time.Now())
	conn := bustest.Fixture(bustest.Client(t, uri, bus.WithClock(clock)).Connection())
	return createRig{srv: srv, clock: clock, known: openServing(t, conn)}
}

type watchAnswer struct {
	watcher *bus.KeyWatcher
	err     error
}

func (r createRig) createUnanswered(t *testing.T, ctx context.Context, keys string) <-chan watchAnswer {
	t.Helper()
	stream := "KV_" + bus.KnownSessionBucket
	before := r.srv.ConsumersOn(t, testwait.Context(t), stream)
	thaw := r.srv.FreezeReplies(t)
	var once sync.Once
	t.Cleanup(func() { once.Do(thaw) })
	armedFor := r.clock.Now().Add(rowServeWait)
	answered := make(chan watchAnswer, 1)
	go func() {
		watcher, err := r.known.watch().KV().WatchKeys(ctx, keys)
		answered <- watchAnswer{watcher: watcher, err: err}
	}()
	testwait.Until(t, "the server to make the consumer whose create's answer it holds", func() (int, bool) {
		consumers := r.srv.ConsumersOn(t, testwait.Context(t), stream)
		return consumers, consumers > before
	})
	r.clock.AwaitArmedAt(t, "the watch create's bound, the store's serve wait on the client's clock", armedFor)
	return answered
}

// If this test fails because it is brittle, delete it.
func TestAKnownSessionWatchCreateWithNoDeadlineEndsAtTheServeWaitOnTheClientsClock(t *testing.T) {
	t.Parallel()
	r := newCreateRig(t)
	watchCtx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	answered := r.createUnanswered(t, watchCtx, ">")
	r.clock.Advance(rowServeWait - time.Nanosecond)
	select {
	case answer := <-answered:
		t.Fatalf("the watch create ended one nanosecond short of the store's %s serve wait: %v", rowServeWait, answer.err)
	default:
	}
	r.clock.Advance(time.Nanosecond)
	answer := testwait.Receive(t, "the watch create's end at the store's serve wait", answered)
	if !errors.Is(answer.err, context.DeadlineExceeded) || !strings.Contains(answer.err.Error(), "drew no answer within "+rowServeWait.String()) {
		t.Fatalf("the watch create at the store's %s serve wait answered %v, want no answer within it (context.DeadlineExceeded)", rowServeWait, answer.err)
	}
}

func TestAKnownSessionWatchCreateCancelledByItsCallerEndsAsACancellation(t *testing.T) {
	t.Parallel()
	r := newCreateRig(t)
	watchCtx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	answered := r.createUnanswered(t, watchCtx, ">")
	cancel()
	answer := testwait.Receive(t, "the cancelled watch create's end", answered)
	if !errors.Is(answer.err, context.Canceled) || errors.Is(answer.err, context.DeadlineExceeded) {
		t.Fatalf("the watch create its caller cancelled answered %v, want context.Canceled and no timeout", answer.err)
	}
}

func TestAKnownSessionWatcherOutlivesTheServeWaitThatBoundItsCreate(t *testing.T) {
	t.Parallel()
	r := newCreateRig(t)
	const sessionID = "ses_known_outlived"
	watchCtx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	watcher, err := r.known.watch().KV().WatchKeys(watchCtx, sessionID)
	if err != nil {
		t.Fatalf("create the watch: %v", err)
	}
	t.Cleanup(func() { _ = watcher.Stop() })
	if first := testwait.Receive(t, "the watch's first delivery, which ends with no key", watcher.Updates()); first != nil {
		t.Fatalf("the watch's first delivery is %s, want the end of an empty first read", first.Key())
	}
	r.clock.Advance(rowServeWait + time.Minute)
	if err := register(t, r.known, KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.outlived"}}); err != nil {
		t.Fatalf("record the session: %v", err)
	}
	entry := testwait.Receive(t, "the watcher's delivery of the record written after the serve wait passed", watcher.Updates())
	if entry == nil || entry.Key() != sessionID || entry.Operation() != jetstream.KeyValuePut {
		t.Fatalf("after the serve wait passed the watcher delivered %v, want the put of %s", entry, sessionID)
	}
}
