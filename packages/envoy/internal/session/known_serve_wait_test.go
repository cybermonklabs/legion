//go:build testhooks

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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rowServeWait is the serve wait the rows open their stores with (WithKnownSessionServeWait): not
// the held client's default timeout (the time left to the test's give-up), not nats.go's five
// seconds and not knownBucketServeWait, so a handle read back with it took the store's wait and no
// other.
const rowServeWait = 7 * time.Minute

// openServing is a known-session store opened on conn with rowServeWait as its serve wait, whose
// bucket its open opened (requireKnownBucket).
func openServing(t *testing.T, conn *natsgo.Conn) *KnownSessions {
	t.Helper()
	logs := &logtest.Buffer{}
	known := openKnownOn(t, conn, stillNow(), WithKnownSessionServeWait(rowServeWait),
		WithKnownSessionLogger(slog.New(slog.NewTextHandler(logs, nil))))
	requireKnownBucket(t, known, logs)
	return known
}

// requireServeWait requires kv, the store's bucket handle, to give rowServeWait to each call whose
// context names no deadline: its jetstream handle's default timeout, read back from nats.go itself
// (jetstream.JetStream.Options), the bound nats.go gives such a call in place of its own five
// seconds, a write's acknowledgement among them; and the wait a reopen of the bucket reads
// (bus.KeyValue.DefaultWait).
func requireServeWait(t *testing.T, what string, kv bus.KeyValue) {
	t.Helper()
	if got := kv.Streams().Options().DefaultTimeout; got != rowServeWait {
		t.Fatalf("%s: the jetstream handle's default timeout is %s, want the store's serve wait, %s", what, got, rowServeWait)
	}
	if got := kv.DefaultWait(); got != rowServeWait {
		t.Fatalf("%s: the handle's wait is %s, want the store's serve wait, %s", what, got, rowServeWait)
	}
}

// A store opened with no serve wait of its own, as every deployment's is, takes
// knownBucketServeWait (knownSessionsDefaults). The store's serve wait is its bucket handle's
// default timeout, so a write or a read whose context names no deadline, as the store's own sweep's
// do, waits it and not nats.go's five seconds; and the handle the store's watcher opens again
// (kvwatch.Watcher.Rewatch, which a reconnect's repair runs) carries it too, as does the legacy
// handle the move installs, whose JetStream MaxWait is the watcher's request wait (startWatch's
// kvwatch.WithRequestWait). The store is on a held client (bustest.HeldClient), whose own default
// timeout is the time left to the test's give-up: the store's wait, given after the client's, is the
// one the handle takes.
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

// createRig is a known-session store on a bus client whose clock is a fake the row moves
// (bus.WithClock) and which sets no request wait, as no deployed client does, so a watcher's create
// through the store's handle is held to the handle's wait, the store's serve wait, on that clock
// (bus.KeyValue.watchWithin); and the server's relay, which the row freezes so the create draws no
// answer. The connection is a fixture's (bustest.Fixture), so the store creates its bucket.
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

// watchAnswer is what a watch create answered: its watcher, or its error.
type watchAnswer struct {
	watcher *bus.KeyWatcher
	err     error
}

// createUnanswered starts a watch of keys through the store's handle under ctx, with the server's
// answers frozen, and returns once the server has made the consumer (ConsumersOn, read beside the
// frozen relay) and the create's bound is armed on the client's clock at the store's serve wait.
// The watch's answer arrives on the channel; the answers are let go at the test's end.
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

// A watch the store's handle creates with no deadline of its own, as its cache watcher's is, ends
// at the store's serve wait on the owning client's clock, and not before: one nanosecond short of
// it the create is still waiting for the answer the server holds, and at it the create ends with an
// error that names the wait and wraps context.DeadlineExceeded. The context nats.go is given is
// shown a deadline (clock.WithShownDeadline), so nats.go gives the create no five seconds of its
// own; the row moves only the fake clock.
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

// A caller that cancels its watch while the create waits ends the create as a cancellation, at
// once, not as a timeout: the serve wait is the create's bound, and the caller's context still ends
// it first. The fake clock does not move.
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

// The serve wait bounds the create alone, never the watcher it built: a watcher whose create was
// answered keeps delivering after the client's clock has moved past the store's serve wait, as the
// store's cache watcher lives for the store's life.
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
	if err := r.known.RecordWithin(testwait.Context(t), KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.outlived"}}); err != nil {
		t.Fatalf("record the session: %v", err)
	}
	entry := testwait.Receive(t, "the watcher's delivery of the record written after the serve wait passed", watcher.Updates())
	if entry == nil || entry.Key() != sessionID || entry.Operation() != jetstream.KeyValuePut {
		t.Fatalf("after the serve wait passed the watcher delivered %v, want the put of %s", entry, sessionID)
	}
}
