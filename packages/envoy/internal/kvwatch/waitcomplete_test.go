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

func blockedInWaitComplete(id uint64) bool {
	trace := traceOf(id)
	header, _, _ := strings.Cut(trace, "\n")
	return strings.Contains(header, "[select") && strings.Contains(trace, "kvwatch.(*Watcher).WaitComplete(")
}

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

func answerWithin(t *testing.T, cause string, answers <-chan error) error {
	t.Helper()
	return testwait.Receive(t, "WaitComplete to return after "+cause+" (a caller gating its start on a servable copy would wait its whole bound out)", answers)
}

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

func anotherBucketsStream(t *testing.T, conn *natsgo.Conn) string {
	t.Helper()
	const bucket = "kvwatch-test-other-stream"
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if _, err := bus.EnsureKeyValue(t.Context(), conn, js, &natsgo.KeyValueConfig{Bucket: bucket}); err != nil {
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
