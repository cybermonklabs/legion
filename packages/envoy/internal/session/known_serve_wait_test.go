package session

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// lateAnswerKV is the known-session bucket's legacy handle whose jetstream twin (lateAnswerJS)
// freezes the server's answers just before the first write through it goes out, until release:
// the server stores that write, and its answer reaches the store only once the test lets it.
type lateAnswerKV struct {
	natsgo.KeyValue
	t     testing.TB
	srv   *testnats.Server
	held  atomic.Bool
	once  sync.Once
	thaws chan func()
}

// hold freezes the server's answers once, and hands the test the function that lets them go.
func (kv *lateAnswerKV) hold() {
	if !kv.held.CompareAndSwap(false, true) {
		return
	}
	thaw := kv.srv.FreezeReplies(kv.t)
	kv.thaws <- func() { kv.once.Do(thaw) }
}

// lateAnswer is how long the server's answer to a write or a watch create is held once the server
// has stored the write or made the consumer: past the five seconds nats.go gives a request whose
// context names no deadline, measured from a moment after the request went out, and far inside
// lateAnswerServeWait.
const lateAnswer = 6 * time.Second

// lateAnswerServeWait is the serve wait the rows open their store with (WithKnownSessionServeWait):
// far past lateAnswer, so a stall of the machine between the request and the row's release of its
// answer cannot end the wait first. Production's own, knownBucketServeWait, is read apart, with no
// clock (TestAKnownSessionStoreOpenedWithNoServeWaitGivesItsHandleKnownBucketServeWait).
const lateAnswerServeWait = 2 * time.Minute

// writeAnsweredLate records record through known with no deadline while the server's answer to it
// is held lateAnswer past the server's store of it, and answers what the write answered. The span
// starts once the server holds the write (StoredOn, read beside the frozen relay), so the hold is
// measured from after the request went out.
func writeAnsweredLate(t *testing.T, srv *testnats.Server, conn *natsgo.Conn, known *KnownSessions, record KnownSession) error {
	t.Helper()
	late := &lateAnswerKV{KeyValue: rawKnown(t, conn), t: t, srv: srv, thaws: make(chan func(), 1)}
	useKnownKV(t, known, late)
	answered := make(chan error, 1)
	go func() { answered <- known.RecordWithin(context.Background(), record) }()
	release := testwait.Receive(t, "the write to reach the twin, which freezes the server's answers", late.thaws)
	t.Cleanup(release)
	ctx := testwait.Context(t)
	testwait.Until(t, "the server to store the write whose answer it holds", func() (uint64, bool) {
		stored := srv.StoredOn(t, ctx, "KV_"+bus.KnownSessionBucket, "$KV."+bus.KnownSessionBucket+"."+record.SessionID)
		return stored, stored > 0
	})
	testwait.Span(t, lateAnswer, "the row's subject is how long the store waits for an answer on nats.go's wall clock, which no fact of the test's reaches")
	release()
	return testwait.Receive(t, "the write's own answer", answered)
}

// openForLateAnswer is a known-session store on a server of its own that admits a client with no
// credential, as StoredOn and ConsumersOn read it, opened on a bus client's connection
// (lateAnswerClient), as the listener's is: on the wall clock, with no request wait, as no deployed
// client has one, and with lateAnswerServeWait as its serve wait. It refuses a lateAnswer that does
// not fall past nats.go's five seconds, and a store whose open did not open its bucket
// (requireKnownBucket), which a row would otherwise meet as a nil watcher.
func openForLateAnswer(t *testing.T) (*testnats.Server, *natsgo.Conn, *KnownSessions) {
	t.Helper()
	if lateAnswer <= 5*time.Second {
		t.Fatalf("the late answer, %s, must fall past nats.go's 5s", lateAnswer)
	}
	srv, uri := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	conn := lateAnswerClient(t, uri)
	logs := &logtest.Buffer{}
	known := openKnownOn(t, conn, time.Now, WithKnownSessionServeWait(lateAnswerServeWait),
		WithKnownSessionLogger(slog.New(slog.NewTextHandler(logs, nil))))
	requireKnownBucket(t, known, logs)
	return srv, conn, known
}

// lateAnswerClient is the connection of a bus client to uri that keeps the wall clock and sets no
// request wait, so a watcher's create takes the store's serve wait and not a client's, and whose
// bucket reads and start steps wait until the test's give-up. The store's open sends the serving
// handle's STREAM.INFO under the client's bucket-read timeout (bus.WithBucketReadTimeout), which no
// option of the store's reaches and which is bus.RequestTimeout's 10 s, on the client's clock, for
// a client that sets none: on the wall clock, for this one. The connection is a fixture's
// (bustest.Fixture), so the store creates its bucket (bus.EnsureKeyValue), and that create's
// handle open is sent again until it is answered, under the client's start hang guard
// (bus.WithStartHangGuard), 36 s on the wall clock for a client that sets none. A held client
// (bustest.HeldClient) would also set a request wait.
func lateAnswerClient(t *testing.T, uri string) *natsgo.Conn {
	t.Helper()
	return bustest.Fixture(bustest.Client(t, uri, bus.WithBucketReadTimeout(testwait.UntilGiveUp(t)),
		bus.WithStartHangGuard(testwait.UntilGiveUp(t))).Connection())
}

// A store opened with no serve wait of its own, as every deployment's is, takes
// knownBucketServeWait (knownSessionsDefaults), and its handle waits the store's serve wait
// (bus.KeyValue.DefaultWait), before and after its watcher moves: the wait the rows below hold
// their answers inside, read with no clock. The store here is openKnownOn's, whose serve wait is
// the test's give-up, so the handle is read against the store's own serve wait.
func TestAKnownSessionStoreOpenedWithNoServeWaitGivesItsHandleKnownBucketServeWait(t *testing.T) {
	t.Parallel()
	if got := knownSessionsDefaults().serveWait; got != knownBucketServeWait {
		t.Fatalf("a store opened with no serve wait of its own waits %s, want knownBucketServeWait, %s", got, knownBucketServeWait)
	}
	_, uri := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	conn := lateAnswerClient(t, uri)
	logs := &logtest.Buffer{}
	known := openKnownOn(t, conn, time.Now, WithKnownSessionLogger(slog.New(slog.NewTextHandler(logs, nil))))
	requireKnownBucket(t, known, logs)
	if got := known.watch().KV().DefaultWait(); got != known.serveWait {
		t.Fatalf("the store's handle waits %s, want the store's serve wait, %s", got, known.serveWait)
	}
	if err := known.watch().Rewatch(testwait.Context(t), conn); err != nil {
		t.Fatalf("move the store's watcher: %v", err)
	}
	if err := known.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("the moved watcher's first read: %v", err)
	}
	if got := known.watch().KV().DefaultWait(); got != known.serveWait {
		t.Fatalf("after the watcher's move the store's handle waits %s, want the store's serve wait, %s", got, known.serveWait)
	}
}

// A write whose caller's context names no deadline, as the store's own sweep's do, waits the
// store's serve wait for each bucket call's answer, as the store's handle promises
// (openKnownBucket), and not nats.go's own five seconds: the server stores the write and its
// answer reaches the store lateAnswer later.
func TestAKnownSessionWriteWhoseCallerNamesNoDeadlineWaitsTheServeWaitForItsAnswer(t *testing.T) {
	t.Parallel()
	srv, conn, known := openForLateAnswer(t)
	record := KnownSession{SessionID: "ses_known_late_answer", Topics: []string{"notifications.team.late_answer"}}
	if err := writeAnsweredLate(t, srv, conn, known, record); err != nil {
		t.Fatalf("a write with no deadline whose answer came %s after the server stored it, inside the %s serve wait: %v", lateAnswer, lateAnswerServeWait, err)
	}
	requireKnownTopics(t, "the store after the late answer", known, record.SessionID, record.Topics)
}

// The same holds after the store's watcher moves its handle (kvwatch.Watcher.Rewatch, which a
// reconnect's repair runs): the bucket opened again carries the serve wait too.
func TestAKnownSessionWriteWithNoDeadlineWaitsTheServeWaitAfterItsWatcherMoves(t *testing.T) {
	t.Parallel()
	srv, conn, known := openForLateAnswer(t)
	if err := known.watch().Rewatch(testwait.Context(t), conn); err != nil {
		t.Fatalf("move the store's watcher: %v", err)
	}
	if err := known.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("the moved watcher's first read: %v", err)
	}
	record := KnownSession{SessionID: "ses_known_late_after_move", Topics: []string{"notifications.team.late_after_move"}}
	if err := writeAnsweredLate(t, srv, conn, known, record); err != nil {
		t.Fatalf("a write with no deadline after the move, whose answer came %s after the server stored it: %v", lateAnswer, err)
	}
	requireKnownTopics(t, "the store after the late answer", known, record.SessionID, record.Topics)
}

// watchAnswer is what a watch create answered: its watcher, or its error.
type watchAnswer struct {
	watcher *bus.KeyWatcher
	err     error
}

// A watch the store's handle creates with no deadline of its own, as its cache watcher's is, waits
// the store's serve wait for the server's answer to its consumer create, as the store's handle
// promises (knownBucketServeWait's documentation), and not nats.go's own five seconds: the server
// makes the consumer and its answer reaches the store lateAnswer later. The span starts once the
// server has made the consumer (ConsumersOn, read beside the frozen relay), so the hold is measured
// from after the create went out.
func TestAKnownSessionWatchCreatedWithNoDeadlineWaitsTheServeWaitForItsAnswer(t *testing.T) {
	t.Parallel()
	srv, _, known := openForLateAnswer(t)
	stream := "KV_" + bus.KnownSessionBucket
	ctx := testwait.Context(t)
	before := srv.ConsumersOn(t, ctx, stream)
	thaw := srv.FreezeReplies(t)
	var once sync.Once
	release := func() { once.Do(thaw) }
	t.Cleanup(release)
	created := make(chan watchAnswer, 1)
	// The watch's context names no deadline, the row's subject; the test cancels it at its end, so
	// the watcher it made ends with the test.
	watchCtx, cancelWatch := context.WithCancel(context.Background())
	t.Cleanup(cancelWatch)
	go func() {
		watcher, err := known.watch().KV().WatchKeys(watchCtx, ">")
		created <- watchAnswer{watcher: watcher, err: err}
	}()
	testwait.Until(t, "the server to make the consumer whose create's answer it holds", func() (int, bool) {
		consumers := srv.ConsumersOn(t, ctx, stream)
		return consumers, consumers > before
	})
	testwait.Span(t, lateAnswer, "the row's subject is how long the store waits for an answer on nats.go's wall clock, which no fact of the test's reaches")
	release()
	answer := testwait.Receive(t, "the watch's own answer", created)
	if answer.err != nil {
		t.Fatalf("a watch created with no deadline, whose answer came %s after the server made its consumer, inside the %s serve wait: %v", lateAnswer, lateAnswerServeWait, answer.err)
	}
	t.Cleanup(func() { _ = answer.watcher.Stop() })
}
