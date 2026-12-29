package kvwatch_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func warnings(records []map[string]any) []string {
	var found []string
	for _, record := range records {
		level, _ := record["level"].(string)
		if level != "WARN" && level != "ERROR" {
			continue
		}
		message, _ := record["msg"].(string)
		errText, _ := record["error"].(string)
		found = append(found, level+" "+message+": "+errText)
	}
	return found
}

func endedLines(records []map[string]any, name string) int {
	count := 0
	for _, record := range records {
		if level, _ := record["level"].(string); level == "INFO" && record["msg"] == name+" watcher ended" {
			count++
		}
	}
	return count
}

func TestEndsWaitTakesAResultSentAsItsContextEnded(t *testing.T) {
	t.Parallel()
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	for attempt := range 1000 {
		before := make(chan error, 1)
		before <- nil
		if _, taken := kvwatch.TakeWithinAfter(ended, before, nil); !taken {
			t.Fatalf("attempt %d: a result sent before the wait was not taken once its context had ended", attempt)
		}
		at := make(chan error, 1)
		if _, taken := kvwatch.TakeWithinAfter(ended, at, func() { at <- nil }); !taken {
			t.Fatalf("attempt %d: a result sent as the wait read its context as ended was not taken", attempt)
		}
	}
	if _, taken := kvwatch.TakeWithinAfter(ended, make(chan error, 1), nil); taken {
		t.Fatal("a wait whose context ended with no result said it had one")
	}
	closed := make(chan struct{})
	close(closed)
	if _, taken := kvwatch.TakeWithinAfter(ended, closed, nil); !taken {
		t.Fatal("a wait for a channel closed before its context ended said the channel was open")
	}
	live, stop := context.WithCancel(context.Background())
	defer stop()
	sent := make(chan error, 1)
	sent <- errors.New("the stop's own error")
	if err, taken := kvwatch.TakeWithinAfter(live, sent, nil); !taken || err == nil || err.Error() != "the stop's own error" {
		t.Fatalf("a wait under a live context read %v, %t; want the stop's own error", err, taken)
	}
}

func testConsumers(t *testing.T, ctx context.Context, kv bus.KeyValue) []string {
	t.Helper()
	stream, err := kv.Streams().Stream(ctx, "KV_"+kv.Bucket())
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
	lister := stream.ConsumerNames(ctx)
	var names []string
	for name := range lister.Name() {
		names = append(names, name)
	}
	if err := lister.Err(); err != nil {
		t.Fatalf("list the bucket's consumers: %v", err)
	}
	return names
}

func TestEndEndsAWatcherArmedAfterTheStop(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	kv := unownedBucket(t, uri)
	held := holdWatch(kv)
	logger, records := jsonLogger(t)
	w := kvwatch.New("test cache", held.handle(), newSeen(), kvwatch.WithLogger(logger))
	w.Start()
	armedWatch(t, held, "the watch to arm its watcher")
	w.Stop()
	ended := make(chan struct{})
	go func() {
		w.End(t.Context())
		close(ended)
	}()
	close(held.release)
	testwait.Receive(t, "End to return once the watch it waited for armed and ended its watcher", ended)
	if consumers := testConsumers(t, testwait.Context(t), kv); len(consumers) != 0 {
		t.Fatalf("consumers after End = %v, want none", consumers)
	}
	if got := warnings(records()); len(got) != 0 {
		t.Fatalf("End logged %q, want nothing", got)
	}
	if got := endedLines(records(), "test cache"); got != 1 {
		t.Fatalf("End logged %d lines saying the watcher ended, want 1", got)
	}
}

func endPastItsDeadline(t *testing.T, end func(), what string) <-chan struct{} {
	t.Helper()
	ids, ended := make(chan uint64, 1), make(chan struct{})
	go func() {
		ids <- goroutinetest.ID()
		end()
		close(ended)
	}()
	id := testwait.Receive(t, "End's goroutine to start", ids)
	testwait.Until(t, "End to wait past its deadline for "+what, func() (string, bool) {
		select {
		case <-ended:
			t.Fatalf("End returned at its deadline while %s had not returned", what)
		default:
		}
		trace, live := goroutinetest.Trace(id)
		header, _, _ := strings.Cut(trace, "\n")
		return trace, live && strings.Contains(header, "[chan receive") && strings.Contains(trace, "kvwatch.(*Watcher).awaitReturn(")
	})
	return ended
}

func TestEndWaitsPastItsDeadlineForAWatchStillStarting(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	kv := unownedBucket(t, uri)
	held := holdWatch(kv)
	logger, records := jsonLogger(t)
	w := kvwatch.New("test cache", held.handle(), newSeen(), kvwatch.WithLogger(logger))
	w.Start()
	armedWatch(t, held, "the watch to arm its watcher")
	ctx, cancel := context.WithDeadline(context.Background(), time.Time{})
	defer cancel()
	ended := endPastItsDeadline(t, func() { w.End(ctx) }, "the watch it found still starting")
	close(held.release)
	testwait.Receive(t, "End to return once the watch it waited for returned", ended)
	listCtx := testwait.Context(t)
	testwait.Until(t, "the late watch's consumer to be deleted", func() ([]string, bool) {
		consumers := testConsumers(t, listCtx, kv)
		return consumers, len(consumers) == 0
	})
	want := strings.Join([]string{
		"ERROR test cache watcher end found a watch or its callback still running: context deadline exceeded",
		"ERROR test cache watcher end failed: delete its consumer: context deadline exceeded",
	}, ", ")
	if got := strings.Join(warnings(records()), ", "); got != want {
		t.Fatalf("End logged %q, want %q", got, want)
	}
	if got := endedLines(records(), "test cache"); got != 0 {
		t.Fatalf("End logged %d lines saying the watcher ended after its deadline passed, want none", got)
	}
}

type failingStopKV struct {
	*heldWatchKV
	stopErr error
}

func (k failingStopKV) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := k.heldWatchKV.Watch(ctx, keys, opts...)
	if err != nil {
		return watcher, err
	}
	return failingStop{KeyWatcher: watcher, err: k.stopErr}, nil
}

func (k failingStopKV) handle() bus.KeyValue { return bus.NewKeyValue(k.legacy, k, k.streams) }

type failingStop struct {
	jetstream.KeyWatcher
	err error
}

func (w failingStop) Stop() error {
	_ = w.KeyWatcher.Stop()
	return w.err
}

func TestALateWatchAfterALostConnectionIsAWarning(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	kv := unownedBucket(t, uri)
	held := failingStopKV{heldWatchKV: holdWatch(kv), stopErr: natsgo.ErrConnectionDraining}
	logger, records := jsonLogger(t)
	w := kvwatch.New("test cache", held.handle(), newSeen(), kvwatch.WithLogger(logger))
	w.Start()
	armedWatch(t, held.heldWatchKV, "the watch to arm its watcher")
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(bus.ErrConnectionLost)
	ended := endPastItsDeadline(t, func() { w.End(ctx) }, "the watch it found still starting")
	close(held.release)
	testwait.Receive(t, "End to return once the watch it waited for returned", ended)
	lost := "WARN test cache watcher end found a watch or its callback still running: " + bus.ErrConnectionLost.Error()
	left := "WARN test cache watcher's consumer was left to the server: the connection was lost before its delete: " +
		bus.Reconnecting(fmt.Errorf("delete its consumer: %w", bus.ErrConnectionLost)).Error()
	if got, want := strings.Join(warnings(records()), ", "), lost+", "+left; got != want {
		t.Fatalf("End logged %q, want %q", got, want)
	}
}

func TestADeleteConsumerAnsweredErrDisconnectedDuringEndIsAWarning(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	held := failingStopKV{heldWatchKV: holdWatch(kv), stopErr: natsgo.ErrDisconnected}
	logger, records := jsonLogger(t)
	w := kvwatch.New("test cache", held.handle(), newSeen(), kvwatch.WithLogger(logger))
	w.Start()
	armedWatch(t, held.heldWatchKV, "the watch to arm its watcher")
	close(held.release)
	eventually(t, "the first read to follow", w.Following)
	w.End(context.Background())
	got := warnings(records())
	for _, line := range got {
		if strings.HasPrefix(line, "ERROR") {
			t.Fatalf("End logged an error for a disconnected delete: %s", line)
		}
	}
	if len(got) != 1 || !strings.Contains(got[0], "WARN") || !strings.Contains(got[0], natsgo.ErrDisconnected.Error()) {
		t.Fatalf("End logged %v, want one WARN naming ErrDisconnected", got)
	}
}

// A watcher's stop deletes its consumer with a CONSUMER.DELETE (nats.go's Stop), so an answer of
// that delete that carries a server's error code, such as that of a consumer the server removed
// already, writes that answer's line where the stop returns it (subscription.stop).
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAStopsDeleteAnsweredWithACodeWritesItsLine(t *testing.T) {
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	held := failingStopKV{heldWatchKV: holdWatch(kv), stopErr: natsgo.ErrConsumerNotFound}
	logger, _ := jsonLogger(t)
	lines := eventlinetest.Install(t, eventline.Listener, "replica-a", time.Hour)
	w := kvwatch.New("test cache", held.handle(), newSeen(), kvwatch.WithLogger(logger))
	w.Start()
	armedWatch(t, held.heldWatchKV, "the watch to arm its watcher")
	close(held.release)
	eventually(t, "the first read to follow", w.Following)
	w.End(context.Background())
	if got, want := deleteLines(t, lines, "subscription.stop"), []float64{10014}; !slices.Equal(got, want) {
		t.Fatalf("End's stop of the watcher wrote CONSUMER.DELETE lines with the codes %v, want %v", got, want)
	}
}

func deleteLines(t *testing.T, lines *eventlinetest.Lines, caller string) []float64 {
	t.Helper()
	var codes []float64
	for _, line := range lines.Entries(t) {
		if line["event"] == "envoy.jetstream_api_error" && line["family"] == "CONSUMER.DELETE" && line["caller"] == caller {
			codes = append(codes, line["code"].(float64))
		}
	}
	return codes
}

func endsWaiting(ids []uint64) int {
	traces := goroutinetest.Traces()
	n := 0
	for _, id := range ids {
		trace := traceIn(traces, id)
		header, _, _ := strings.Cut(trace, "\n")
		parked := strings.Contains(header, "[select") || strings.Contains(header, "[sync.Mutex.Lock")
		if parked && strings.Contains(trace, "kvwatch.(*Watcher).End(") {
			n++
		}
	}
	return n
}

func TestEndCalledTwiceAtOnceReturnsForBoth(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	kv := unownedBucket(t, uri)
	held := holdWatch(kv)
	logger, records := jsonLogger(t)
	w := kvwatch.New("test cache", held.handle(), newSeen(), kvwatch.WithLogger(logger))
	w.Start()
	armedWatch(t, held, "the watch to arm its watcher")
	ended := make(chan struct{}, 2)
	calling := make(chan uint64, 2)
	for range 2 {
		go func() {
			calling <- goroutinetest.ID()
			w.End(t.Context())
			ended <- struct{}{}
		}()
	}
	ids := make([]uint64, 0, 2)
	for range 2 {
		ids = append(ids, testwait.Receive(t, "an End caller's goroutine id", calling))
	}
	testwait.Until(t, "both Ends to wait for the watch", func() (int, bool) {
		select {
		case <-ended:
			t.Fatal("an End returned while the watch it found still starting had not returned")
		default:
		}
		n := endsWaiting(ids)
		return n, n == len(ids)
	})
	close(held.release)
	for range 2 {
		testwait.Receive(t, "both Ends to return once the watch they waited for had finished", ended)
	}
	if consumers := testConsumers(t, testwait.Context(t), kv); len(consumers) != 0 {
		t.Fatalf("consumers after both Ends = %v, want none", consumers)
	}
	if got := warnings(records()); len(got) != 0 {
		t.Fatalf("End logged %q, want nothing", got)
	}
}

func endWithAHeldWatchCreate(t *testing.T) (*bus.Client, bus.KeyValue, func()) {
	t.Helper()
	client, kv := clientBucket(t, testnats.URL(t))
	held := holdWatch(kv)
	release := sync.OnceFunc(func() { close(held.release) })
	t.Cleanup(release)
	w := kvwatch.New("test cache", held.handle(), newSeen(), kvwatch.WithStreamProbeInterval(0))
	w.Start()
	testwait.Receive(t, "the watch's create to be held", held.watched)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		w.End(t.Context())
	}()
	t.Cleanup(func() {
		release()
		testwait.ReceiveInCleanup(t, "End at cleanup", ended)
	})
	wait(t, ended, "End to return while the watch's create is still held")
	return client, kv, release
}

func TestEndOnAnOwnedBucketReturnsWhileItsWatchCreateIsHeld(t *testing.T) {
	t.Parallel()
	t.Run("no consumer is left after the create's release", func(t *testing.T) {
		t.Parallel()
		_, kv, release := endWithAHeldWatchCreate(t)
		release()
		listCtx := testwait.Context(t)
		testwait.Until(t, "the late watch's consumer to be deleted", func() ([]string, bool) {
			consumers := testConsumers(t, listCtx, kv)
			return consumers, len(consumers) == 0
		})
	})
	t.Run("the capture's join waits for the held create", func(t *testing.T) {
		t.Parallel()
		client, _, release := endWithAHeldWatchCreate(t)
		closeIt, _, joinTransport := client.CaptureClose()
		closeIt()
		if !client.Connection().IsClosed() {
			t.Fatal("the capture's close returned with the client's connection still open")
		}
		ids, joined := make(chan uint64, 1), make(chan struct{})
		go func() {
			defer close(joined)
			ids <- goroutinetest.ID()
			joinTransport()
		}()
		t.Cleanup(func() {
			release()
			testwait.ReceiveInCleanup(t, "the transport join at cleanup", joined)
		})
		joiner := testwait.Receive(t, "the transport join's goroutine to start", ids)
		testwait.Until(t, "the connection's transport join to wait for the held watch create", func() (string, bool) {
			select {
			case <-joined:
				t.Fatal("the connection's transport join returned while the watch's create was still held")
			default:
			}
			trace, live := goroutinetest.Trace(joiner)
			header, _, _ := strings.Cut(trace, "\n")
			parked := live && !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable")
			return trace, parked && strings.Contains(trace, ".(*transportTails).join(")
		})
		release()
		wait(t, joined, "the connection's transport join to return once the watch's create was released")
	})
}

func TestAFailedConsumerDeleteAtTheEndIsAnError(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn, kv := bucket(t, uri)
	logger, records := jsonLogger(t)
	w := kvwatch.New("test cache", kv, newSeen(), kvwatch.WithLogger(logger))
	w.Start()
	eventually(t, "the first scan", w.Ready)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteKeyValue("kvwatch-test"); err != nil {
		t.Fatalf("delete bucket: %v", err)
	}
	w.End(testwait.Context(t))
	if got, want := strings.Join(warnings(records()), ", "), "ERROR test cache watcher end failed: nats: stream not found"; got != want {
		t.Fatalf("End logged %q, want %q", got, want)
	}
}

func TestEndIsBoundedByItsContext(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	_, kv := bucket(t, uri)
	held := newHeldStopKV(kv.WatchHandle())
	defer close(held.release)
	logger, records := jsonLogger(t)
	w := kvwatch.New("test cache", bus.NewKeyValue(kv.Legacy(), held, kv.Streams()), newSeen(),
		kvwatch.WithLogger(logger), kvwatch.WithAfterFunc((&pending{}).afterFunc()), kvwatch.WithStreamProbeInterval(0))
	t.Cleanup(w.Stop)
	w.Start()
	if err := w.WaitReady(testwait.Context(t)); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	thaw := srv.Freeze(t)
	defer thaw()

	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	ended := make(chan struct{})
	go func() {
		w.End(ctx)
		close(ended)
	}()
	testwait.Receive(t, "End to enter the held stop", held.entered)
	cause := errors.New("shutdown canceled while the consumer delete was unanswered")
	cancel(cause)
	testwait.Receive(t, "End to return on cancellation", ended)
	select {
	case <-held.returned:
		t.Fatal("the stop returned before its unanswered delete was released")
	default:
	}
	if got, want := strings.Join(warnings(records()), ", "), "ERROR test cache watcher end failed: delete its consumer: "+cause.Error(); got != want {
		t.Fatalf("End logged %q, want %q", got, want)
	}
	if got := endedLines(records(), "test cache"); got != 0 {
		t.Fatalf("End logged %d lines saying the watcher ended while its stop was unanswered, want none", got)
	}
}

func probeHeldInFlight(t *testing.T, uri string) (*kvwatch.Watcher, *kvwatchtest.HeldStreamRead, func() []map[string]any, <-chan struct{}) {
	t.Helper()
	return probeHeld(t, unownedBucket(t, uri))
}

func unownedBucket(t *testing.T, uri string) bus.KeyValue {
	t.Helper()
	_, owned := bucket(t, uri)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	legacyStreams, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream on a connection no client owns: %v", err)
	}
	legacy, err := legacyStreams.KeyValue(owned.Bucket())
	if err != nil {
		t.Fatalf("the bucket on a connection no client owns: %v", err)
	}
	streams, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("jetstream on a connection no client owns: %v", err)
	}
	watch, err := streams.KeyValue(t.Context(), owned.Bucket())
	if err != nil {
		t.Fatalf("the bucket's watch handle on a connection no client owns: %v", err)
	}
	return bus.NewKeyValue(legacy, watch, streams)
}

func probeHeld(t *testing.T, kv bus.KeyValue) (*kvwatch.Watcher, *kvwatchtest.HeldStreamRead, func() []map[string]any, <-chan struct{}) {
	t.Helper()
	held := kvwatchtest.NewHeldStreamRead(t, kv.Streams())
	logger, records := jsonLogger(t)
	timers := &pending{}
	w := kvwatch.New("test cache", bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), held), newSeen(),
		kvwatch.WithLogger(logger), kvwatch.WithAfterFunc(timers.afterFunc()))
	w.Start()
	eventually(t, "the first read's completion", w.Following)
	held.Hold()
	probe := timers.last(t, probeEvery)
	probed := make(chan struct{})
	go func() {
		defer close(probed)
		probe.fire()
	}()
	wait(t, held.Reached(), "the probe's read of the stream to begin")
	return w, held, records, probed
}

func parkedInEnd(id uint64) bool {
	header := fmt.Sprintf("goroutine %d [", id)
	for _, trace := range goroutinetest.Traces() {
		if state, found := strings.CutPrefix(trace, header); found {
			return strings.HasPrefix(state, "select") && strings.Contains(trace, "kvwatch.(*Watcher).end(")
		}
	}
	return false
}

func TestEndWaitsForAReadOfTheStreamAlreadySent(t *testing.T) {
	w, held, records, probed := probeHeldInFlight(t, testnats.URL(t))
	started := make(chan uint64, 1)
	ended := make(chan struct{})
	var readReturnedFirst atomic.Bool
	go func() {
		started <- goroutinetest.ID()
		w.End(t.Context())
		select {
		case <-held.Returned():
			readReturnedFirst.Store(true)
		default:
		}
		close(ended)
	}()
	ending := testwait.Receive(t, "End's goroutine to start", started)
	eventually(t, "End to wait while the probe's read of the stream is held", func() bool {
		select {
		case <-ended:
			t.Fatal("End returned while the probe's read of the bucket's stream was held")
		default:
		}
		return parkedInEnd(ending)
	})
	held.Let()
	wait(t, ended, "End to return once the probe's read of the stream returned")
	if !readReturnedFirst.Load() {
		t.Fatal("End returned before the probe's read of the bucket's stream it was to wait for")
	}
	wait(t, probed, "the probe to end")
	if got := warnings(records()); len(got) != 0 {
		t.Fatalf("End logged %q, want nothing", got)
	}
	if got := endedLines(records(), "test cache"); got != 1 {
		t.Fatalf("End logged %d lines saying the watcher ended, want 1", got)
	}
}

func TestEndWaitsPastItsDeadlineForAReadOfTheStreamStillInFlight(t *testing.T) {
	srv, uri := testnats.Start(t)
	w, held, records, _ := probeHeldInFlight(t, uri)

	thaw := srv.Freeze(t)
	t.Cleanup(thaw)

	ctx, cancel := context.WithDeadline(t.Context(), time.Time{})
	defer cancel()
	ended := endPastItsDeadline(t, func() { w.End(ctx) }, "the read of its bucket's stream")
	held.Let()
	testwait.Receive(t, "End to return once the read of the stream returned", ended)
	want := strings.Join([]string{
		"ERROR test cache watcher end found a watch or its callback still running: context deadline exceeded",
		"ERROR test cache watcher end failed: delete its consumer: context deadline exceeded",
	}, ", ")
	if got := strings.Join(warnings(records()), ", "); got != want {
		t.Fatalf("End logged %q, want %q", got, want)
	}
	if got := endedLines(records(), "test cache"); got != 0 {
		t.Fatalf("End logged %d lines saying the watcher ended while its consumer's delete and a read of the stream were unanswered, want none", got)
	}
}

type heldProbeRead struct{ leaf, waiter uint64 }

func creatorOf(trace string) (uint64, bool) {
	at := strings.LastIndex(trace, " in goroutine ")
	if at < 0 {
		return 0, false
	}
	number, _, _ := strings.Cut(trace[at+len(" in goroutine "):], "\n")
	id, err := strconv.ParseUint(strings.TrimSpace(number), 10, 64)
	return id, err == nil
}

func findHeldProbeRead(t *testing.T) heldProbeRead {
	t.Helper()
	return testwait.Until(t, "the probe's held read of the stream and the goroutine waiting for it", func() (heldProbeRead, bool) {
		for _, leaf := range goroutinetest.Running("kvwatchtest.(*HeldStreamRead).Stream(") {
			leafTrace, _ := goroutinetest.Trace(leaf)
			waiter, ok := creatorOf(leafTrace)
			if !ok {
				continue
			}
			waiterTrace, live := goroutinetest.Trace(waiter)
			if !live {
				continue
			}
			probe, ok := creatorOf(waiterTrace)
			if !ok {
				continue
			}
			if probeTrace, live := goroutinetest.Trace(probe); live && strings.Contains(probeTrace, ".probeHeld.func") {
				return heldProbeRead{leaf: leaf, waiter: waiter}, true
			}
		}
		return heldProbeRead{}, false
	})
}

func TestEndOnAnOwnedBucketEndsTheProbeAtItsHaltAndLeavesTheHeldReadToItsConnection(t *testing.T) {
	t.Parallel()
	client, kv := clientBucket(t, testnats.URL(t))
	w, held, _, probed := probeHeld(t, kv)
	read := findHeldProbeRead(t)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		w.End(t.Context())
	}()
	t.Cleanup(func() {
		held.Let()
		testwait.ReceiveInCleanup(t, "End at cleanup", ended)
	})
	wait(t, ended, "End to return while the probe's read of the stream is still held")
	wait(t, probed, "the probe's body to end at the watcher's halt")
	select {
	case <-held.Returned():
		t.Fatal("the probe's read of the stream returned before its release; want End to end the probe's body at the halt and leave the held read on its connection")
	default:
	}
	closeIt, _, joinTransport := client.CaptureClose()
	closeIt()
	if !client.Connection().IsClosed() {
		t.Fatal("the capture's close returned with the client's connection still open")
	}
	leafHeader := fmt.Sprintf("goroutine %d ", read.leaf)
	testwait.Until(t, "the held read's waiter, and every other goroutine it started, to leave once the connection closed", func() ([]string, bool) {
		var others []string
		for _, trace := range startedIn(read.waiter, "") {
			if !strings.HasPrefix(trace, leafHeader) {
				others = append(others, trace)
			}
		}
		return others, !goroutinetest.Live(read.waiter) && len(others) == 0
	})
	select {
	case <-held.Returned():
		t.Fatal("the probe's read of the stream returned before its release, after the connection closed")
	default:
	}
	ids, joined := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(joined)
		ids <- goroutinetest.ID()
		joinTransport()
	}()
	t.Cleanup(func() {
		held.Let()
		testwait.ReceiveInCleanup(t, "the transport join at cleanup", joined)
	})
	joiner := testwait.Receive(t, "the transport join's goroutine to start", ids)
	testwait.Until(t, "the connection's transport join to wait for the held read of the stream", func() (string, bool) {
		select {
		case <-joined:
			t.Fatal("the connection's transport join returned while the probe's read of the stream was still held")
		default:
		}
		trace, live := goroutinetest.Trace(joiner)
		header, _, _ := strings.Cut(trace, "\n")
		parked := live && !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable")
		return trace, parked && strings.Contains(trace, ".(*transportTails).join(")
	})
	held.Let()
	wait(t, held.Returned(), "the held read of the stream to return after its release")
	wait(t, joined, "the connection's transport join to return once the held read returned")
}

func enteredCallbackWatcher(t *testing.T, options ...kvwatch.Option) (*kvwatch.Watcher, *atomic.Int32, func()) {
	t.Helper()
	_, kv := bucket(t, testnats.URL(t))
	for _, key := range []string{"first", "second"} {
		if _, err := kv.Put(key, []byte("1")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	entered, release := make(chan struct{}), make(chan struct{})
	releaseCallback := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseCallback)
	callbacks := new(atomic.Int32)
	w := kvwatch.New("test cache", kv, newSeen(), append(options, kvwatch.WithBeforeApply(func(kvwatch.Read) {
		if callbacks.Add(1) == 1 {
			close(entered)
			<-release
		}
	}))...)
	w.Start()
	testwait.Receive(t, "the first cache callback to begin", entered)
	return w, callbacks, releaseCallback
}

func TestEndWaitsForAnEnteredCacheCallbackAndStartsNoneAfterItsStop(t *testing.T) {
	t.Parallel()
	w, callbacks, releaseCallback := enteredCallbackWatcher(t)
	ids, ended := make(chan uint64, 1), make(chan struct{})
	go func() {
		ids <- goroutinetest.ID()
		w.End(t.Context())
		close(ended)
	}()
	t.Cleanup(func() {
		releaseCallback()
		testwait.ReceiveInCleanup(t, "End after releasing its entered callback", ended)
	})
	ending := testwait.Receive(t, "End's goroutine to start", ids)
	eventually(t, "End to wait for the cache callback it found entered", func() bool {
		select {
		case <-ended:
			t.Fatal("End returned while the cache callback it found entered had not returned")
		default:
		}
		return parkedInEnd(ending)
	})
	releaseCallback()
	testwait.Receive(t, "End to return once the entered cache callback returned", ended)
	if got := callbacks.Load(); got != 1 {
		t.Fatalf("cache callbacks begun = %d, want only the one entered before End's stop", got)
	}
}

func TestEndWaitsPastItsDeadlineForAnEnteredCacheCallback(t *testing.T) {
	t.Parallel()
	logger, records := jsonLogger(t)
	w, callbacks, releaseCallback := enteredCallbackWatcher(t, kvwatch.WithLogger(logger), kvwatch.WithStreamProbeInterval(0))
	ctx, cancel := context.WithDeadline(t.Context(), time.Time{})
	defer cancel()
	ended := endPastItsDeadline(t, func() { w.End(ctx) }, "the cache callback it found entered")
	releaseCallback()
	testwait.Receive(t, "End to return once the entered cache callback returned", ended)
	want := strings.Join([]string{
		"ERROR test cache watcher end found a watch or its callback still running: context deadline exceeded",
		"ERROR test cache watcher end failed: delete its consumer: context deadline exceeded",
	}, ", ")
	if got := strings.Join(warnings(records()), ", "); got != want {
		t.Fatalf("End logged %q, want %q", got, want)
	}
	if got := callbacks.Load(); got != 1 {
		t.Fatalf("cache callbacks begun = %d, want only the one entered before End's stop", got)
	}
}
