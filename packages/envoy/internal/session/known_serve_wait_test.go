package session

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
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
// context names no deadline, measured from a moment after the request went out, and well inside
// knownBucketServeWait.
const lateAnswer = 6 * time.Second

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
// (bustest.Client), as the listener's is: on the wall clock, with no request wait, as no deployed
// client has one. It refuses a lateAnswer that does not fall past nats.go's five seconds and well
// inside the serve wait.
func openForLateAnswer(t *testing.T) (*testnats.Server, *natsgo.Conn, *KnownSessions) {
	t.Helper()
	if lateAnswer <= 5*time.Second || lateAnswer+3*time.Second > knownBucketServeWait {
		t.Fatalf("the late answer, %s, must fall past nats.go's 5s and well inside the serve wait, %s", lateAnswer, knownBucketServeWait)
	}
	srv, uri := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	conn := bustest.Fixture(bustest.Client(t, uri).Connection())
	return srv, conn, openKnownOn(t, conn, time.Now)
}

// A write whose caller's context names no deadline, as the store's own touch sweep's does, waits
// knownBucketServeWait for each bucket call's answer, as the store's handle promises
// (openKnownBucket), and not nats.go's own five seconds: the server stores the write and its
// answer reaches the store lateAnswer later.
func TestAKnownSessionWriteWhoseCallerNamesNoDeadlineWaitsTheServeWaitForItsAnswer(t *testing.T) {
	t.Parallel()
	srv, conn, known := openForLateAnswer(t)
	record := KnownSession{SessionID: "ses_known_late_answer", Topics: []string{"notifications.team.late_answer"}}
	if err := writeAnsweredLate(t, srv, conn, known, record); err != nil {
		t.Fatalf("a write with no deadline whose answer came %s after the server stored it, inside the %s serve wait: %v", lateAnswer, knownBucketServeWait, err)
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
// knownBucketServeWait for the server's answer to its consumer create, as the store's handle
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
	go func() {
		watcher, err := known.watch().KV().WatchKeys(context.Background(), ">")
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
		t.Fatalf("a watch created with no deadline, whose answer came %s after the server made its consumer, inside the %s serve wait: %v", lateAnswer, knownBucketServeWait, answer.err)
	}
	t.Cleanup(func() { _ = answer.watcher.Stop() })
}
