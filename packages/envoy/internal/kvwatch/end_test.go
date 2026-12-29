package kvwatch_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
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
	_, kv := bucket(t, uri)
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

func TestAWatchStillStartingAtEndsDeadlineIsAnError(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	held := holdWatch(kv)
	logger, records := jsonLogger(t)
	w := kvwatch.New("test cache", held.handle(), newSeen(), kvwatch.WithLogger(logger))
	w.Start()
	armedWatch(t, held, "the watch to arm its watcher")
	ctx, cancel := context.WithDeadline(context.Background(), time.Time{})
	defer cancel()
	w.End(ctx)
	close(held.release)
	listCtx := testwait.Context(t)
	testwait.Until(t, "the late watch to delete its consumer", func() ([]string, bool) {
		consumers := testConsumers(t, listCtx, kv)
		return consumers, len(consumers) == 0
	})
	if got, want := strings.Join(warnings(records()), ", "), "ERROR test cache watcher end found a watch still starting: context deadline exceeded"; got != want {
		t.Fatalf("End logged %q, want %q", got, want)
	}
	if got := endedLines(records(), "test cache"); got != 0 {
		t.Fatalf("End logged %d lines saying the watcher ended after it gave up on a watch, want none", got)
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
	_, kv := bucket(t, uri)
	held := failingStopKV{heldWatchKV: holdWatch(kv), stopErr: natsgo.ErrConnectionDraining}
	logger, records := jsonLogger(t)
	w := kvwatch.New("test cache", held.handle(), newSeen(), kvwatch.WithLogger(logger))
	w.Start()
	armedWatch(t, held.heldWatchKV, "the watch to arm its watcher")
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(bus.ErrConnectionLost)
	w.End(ctx)
	close(held.release)
	testwait.Until(t, "the late watch's stop to be logged", func() ([]string, bool) {
		logged := warnings(records())
		return logged, len(logged) == 2
	})
	lost := "WARN test cache watcher end found a watch still starting: " + bus.ErrConnectionLost.Error()
	late := "WARN test cache watcher's consumer was left to the server: the connection was lost before its delete: " +
		bus.ErrConnectionLost.Error() + ": " + natsgo.ErrConnectionDraining.Error()
	if got, want := strings.Join(warnings(records()), ", "), lost+", "+late; got != want {
		t.Fatalf("End and the late watch logged %q, want %q", got, want)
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
	_, kv := bucket(t, uri)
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
	_, kv := bucket(t, uri)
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

func TestAReadOfTheStreamStillInFlightAtEndsDeadlineIsAnError(t *testing.T) {
	srv, uri := testnats.Start(t)
	w, _, records, _ := probeHeldInFlight(t, uri)

	thaw := srv.Freeze(t)
	t.Cleanup(thaw)

	ctx, cancel := context.WithDeadline(t.Context(), time.Time{})
	defer cancel()
	w.End(ctx)
	want := strings.Join([]string{
		"ERROR test cache watcher end failed: delete its consumer: context deadline exceeded",
		"ERROR test cache watcher end found a read of its bucket's stream still in flight: context deadline exceeded",
	}, ", ")
	if got := strings.Join(warnings(records()), ", "); got != want {
		t.Fatalf("End logged %q, want %q", got, want)
	}
	if got := endedLines(records(), "test cache"); got != 0 {
		t.Fatalf("End logged %d lines saying the watcher ended while its consumer's delete and a read of the stream were unanswered, want none", got)
	}
}
