package kvwatch_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// blockedInWaitComplete reports whether this caller is waiting for a servable copy.
func blockedInWaitComplete(id uint64) bool {
	trace := traceOf(id)
	header, _, _ := strings.Cut(trace, "\n")
	return strings.Contains(header, "[select") && strings.Contains(trace, "kvwatch.(*Watcher).WaitComplete(")
}

// waitCompleteBlocked starts WaitComplete under ctx in the background and returns the channel its
// answer arrives on, once that call is parked on its wake-up. Each test turns on its cause only
// after that, so the answer it reads is the wake the cause makes, never a state the call found
// already changed before it waited.
func waitCompleteBlocked(t *testing.T, ctx context.Context, w *kvwatch.Watcher) <-chan error {
	t.Helper()
	answers := make(chan error, 1)
	calling := make(chan uint64, 1)
	go func() {
		calling <- goroutinetest.ID()
		answers <- w.WaitComplete(ctx)
	}()
	id := testwait.Receive(t, "the WaitComplete caller's goroutine id", calling)
	eventually(t, "WaitComplete to block on its wake-up", func() bool { return blockedInWaitComplete(id) })
	return answers
}

// answerWithin reads the answer of a WaitComplete waiting on cause (testwait.Receive), failing the
// test, naming cause, when none has come by testwait's margin before the test binary's deadline:
// that is the wake-up cause does not make. Each WaitComplete these tests make waits under its
// test's own context (t.Context), which has no deadline, so a missing wake-up holds the call until
// this wait gives up, and no bound of the call's decides the row.
func answerWithin(t *testing.T, cause string, answers <-chan error) error {
	t.Helper()
	return testwait.Receive(t, "WaitComplete to return after "+cause+" (a caller gating its start on a servable copy would wait its whole bound out)", answers)
}

// refillingWatcher is a watcher of the test bucket whose first read stalls and ends at its scan's
// idle wait, with the re-read that read armed left unfired: the cache is ready and its copy is not
// servable (kvwatch.ErrRefilling), which is the state a WaitComplete blocks in. Nothing fires that
// re-read, and no periodic probe runs, so only what each test turns on can end such a wait. It
// returns the watcher and the waits it armed, the re-read among them.
func refillingWatcher(t *testing.T, kv bus.KeyValue) (*kvwatch.Watcher, *armed) {
	t.Helper()
	into := newSeen()
	arm := &armed{}
	now := newClock()
	w := kvwatch.New("test cache", scripted(kv, stallsAfter(0)).handle(), into,
		kvwatch.WithAfterFunc(arm.afterFunc()), kvwatch.WithScanIdleAfterFunc(arm.idleFunc()), kvwatch.WithNow(now.Now),
		kvwatch.WithStreamProbeInterval(0))
	t.Cleanup(w.Stop)
	w.Start()
	testwait.Until(t, "the first read to begin", func() ([]kvwatch.Read, bool) {
		reads := into.reads()
		return reads, len(reads) == 1
	})
	now.advance(kvwatch.ScanIdleTimeout)
	arm.fireIdle(t)
	eventually(t, "the first read to end as timed out", w.Ready)
	if err := w.Servable(); !errors.Is(err, kvwatch.ErrRefilling) {
		t.Fatalf("a copy no read of the bucket completed answers Servable %v; nothing would block in WaitComplete", err)
	}
	return w, arm
}

// A first start that fails with no watcher current completes no read until a Rewatch, so a caller
// waiting for a servable copy is answered its error at once rather than waiting its own bound out.
func TestWaitCompleteReturnsOnAFailedFirstStart(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, kv := clientBucket(t, uri)
	bustest.Close(t, client)
	w := kvwatch.New("test cache", kv, newSeen())
	t.Cleanup(w.Stop)

	ctx := t.Context()
	answers := waitCompleteBlocked(t, ctx, w)
	w.Start()

	err := answerWithin(t, "a first start that failed with no watcher current", answers)
	if err == nil || !errors.Is(err, w.Err()) {
		t.Fatalf("WaitComplete after a failed first start = %v, want the terminal error Err records (%v)", err, w.Err())
	}
}

// recreatedStreams reads the bucket's own stream until the test moves it to another bucket's,
// which is what a bucket deleted and created again under a live watcher looks like to Check: a
// stream created at a moment that is not the one the watch recorded. Deleting the bucket for real
// would also end the watcher, and that end records a terminal error of its own, so the wake this
// test is about would no longer be the only one that can answer its wait.
type recreatedStreams struct {
	jetstream.JetStream

	other     string
	recreated *atomic.Bool
}

func (s recreatedStreams) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	if s.recreated.Load() {
		name = s.other
	}
	return s.JetStream.Stream(ctx, name)
}

// anotherBucketsStream is the stream of a second bucket, created here: it was created at its own
// moment, which is the whole of what Check compares.
func anotherBucketsStream(t *testing.T, conn *natsgo.Conn) string {
	t.Helper()
	const bucket = "kvwatch-test-other-stream"
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if _, err := bustest.EnsureKeyValue(t.Context(), conn, js, &natsgo.KeyValueConfig{Bucket: bucket}); err != nil {
		t.Fatalf("create %s: %v", bucket, err)
	}
	return "KV_" + bucket
}

// A bucket recreated under a live watcher, which Check records as that watcher's terminal error,
// completes no read until a Rewatch reads the new bucket, so a caller waiting for a servable copy
// is answered that error rather than waiting its own bound out. The view refuses every read until
// then (store.Registry.RolesHeldBy reads the error first too), so answering such a wait nil would
// release a caller onto a view that answers nothing.
func TestWaitCompleteReturnsWhenCheckFindsTheBucketRecreated(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn, kv := bucket(t, uri)
	recreated := &atomic.Bool{}
	streams := recreatedStreams{JetStream: kv.Streams(), other: anotherBucketsStream(t, conn), recreated: recreated}
	w, _ := refillingWatcher(t, bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), streams))

	ctx := t.Context()
	answers := waitCompleteBlocked(t, ctx, w)
	recreated.Store(true)
	if err := w.Check(); err != nil {
		t.Fatalf("Check on the recreated bucket: %v", err)
	}

	err := answerWithin(t, "Check recording a bucket recreated under the watcher", answers)
	if err == nil || !strings.Contains(err.Error(), "was recreated under its watcher") {
		t.Fatalf("WaitComplete after Check found the bucket recreated = %v, want the recreate Err records (%v)", err, w.Err())
	}
}

// A watcher that ends on its own - its connection closed - freezes the cache until a Rewatch, so a
// caller waiting for a servable copy is answered the end's terminal error rather than waiting its
// own bound out.
func TestWaitCompleteReturnsWhenTheWatcherEndsOnItsOwn(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, kv := clientBucket(t, uri)
	w, _ := refillingWatcher(t, kv)

	ctx := t.Context()
	answers := waitCompleteBlocked(t, ctx, w)
	bustest.Close(t, client)

	err := answerWithin(t, "the watcher ending on its own", answers)
	if err == nil || !errors.Is(err, w.Err()) {
		t.Fatalf("WaitComplete after the watcher ended = %v, want the terminal error Err records (%v)", err, w.Err())
	}
}

// A stopped watcher arms nothing and completes no read, so a caller waiting for a servable copy at
// a shutdown is answered at once rather than holding the shutdown for its own bound.
func TestWaitCompleteReturnsWhenStopRetiresTheWatcher(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	w, _ := refillingWatcher(t, kv)

	ctx := t.Context()
	answers := waitCompleteBlocked(t, ctx, w)
	w.Stop()

	err := answerWithin(t, "Stop retiring the watcher", answers)
	if err == nil || !strings.Contains(err.Error(), "stopped before a read of its bucket completed") {
		t.Fatalf("WaitComplete after Stop = %v, want the stop named", err)
	}
}

// The read the watcher arms for itself after a scan that timed out is what ends the wait in the
// ordinary case: its completion makes the copy servable, and the waiter is released then, with no
// Rewatch and no poll of its own.
func TestWaitCompleteReturnsWhenTheWatchersOwnReReadCompletes(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	if _, err := kv.Put("key", []byte("1")); err != nil {
		t.Fatalf("put: %v", err)
	}
	w, arm := refillingWatcher(t, kv)

	ctx := t.Context()
	answers := waitCompleteBlocked(t, ctx, w)
	arm.fireIt(t)

	if err := answerWithin(t, "the watcher's own re-read completing", answers); err != nil {
		t.Fatalf("WaitComplete after the re-read completed = %v, want nil", err)
	}
	if err := w.Servable(); err != nil {
		t.Fatalf("the wait returned nil over a copy Servable refuses (%v)", err)
	}
}

// A copy that is merely refilling is not an early return: the watcher runs, nothing is recorded
// against it, and the wait ends with its caller's own deadline, which is what bounds a listener's
// startup gate.
func TestWaitCompleteReturnsItsContextsErrorWhileTheCopyIsRefilling(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	w, _ := refillingWatcher(t, kv)

	// The caller's deadline is the case's input, on a fake clock the test moves past it once the
	// call waits.
	fake := clocktest.New(time.Now())
	ctx, cancel := fake.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	answers := waitCompleteBlocked(t, ctx, w)
	fake.Advance(200 * time.Millisecond)

	err := answerWithin(t, "its context ending", answers)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitComplete on a refilling copy = %v, want its context's deadline", err)
	}
	if w.Err() != nil {
		t.Fatalf("the watcher recorded %v; the wait is meant to have ended on its context alone", w.Err())
	}
}
