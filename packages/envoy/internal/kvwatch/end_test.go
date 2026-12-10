package kvwatch_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// warnings is every WARN or ERROR record, each as its level, message and error.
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

// endedLines counts the INFO records saying name's watcher ended (Watcher.End).
func endedLines(records []map[string]any, name string) int {
	count := 0
	for _, record := range records {
		if level, _ := record["level"].(string); level == "INFO" && record["msg"] == name+" watcher ended" {
			count++
		}
	}
	return count
}

// End's wait for a stop's result, or for a watch still starting, takes a result sent by the moment
// it reads its context as ended: a result that came as the context ended is a stop that returned,
// and saying it was unanswered would be a false ERROR. ended sends the result at exactly that
// moment, after the wait has read the context as ended and before its last read. Every way it can
// meet the two is held: the result before an ended context, the result at the context's end, a
// context ended with no result, and a closed channel, as End's wait for a watch sees one.
func TestEndsWaitTakesAResultSentAsItsContextEnded(t *testing.T) {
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

// testConsumers lists the test bucket's consumers.
func testConsumers(t *testing.T, conn *natsgo.Conn) []string {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	var names []string
	for name := range js.ConsumerNames("KV_kvwatch-test") {
		names = append(names, name)
	}
	return names
}

// A watch still starting when the shutdown stops the watcher arms a watcher after the stop. End
// waits for that watch and ends its watcher too, deleting its consumer, so nothing is left for the
// connection's drain to delete.
func TestEndEndsAWatcherArmedAfterTheStop(t *testing.T) {
	uri := testnats.URL(t)
	conn, kv := bucket(t, uri)
	held := holdWatch(kv)
	logger, records := jsonLogger(t)
	w := kvwatch.New("test cache", held.handle(), newSeen(), kvwatch.WithLogger(logger))
	w.Start()
	armedWatch(t, held, "the watch to arm its watcher")
	w.Stop()
	ended := make(chan struct{})
	go func() {
		// Under the test's own context, which has no deadline: End's return is the fact the row
		// waits for, and only the wait below ends that wait.
		w.End(t.Context())
		close(ended)
	}()
	close(held.release)
	testwait.Receive(t, "End to return once the watch it waited for armed and ended its watcher", ended)
	if consumers := testConsumers(t, conn); len(consumers) != 0 {
		t.Fatalf("consumers after End = %v, want none", consumers)
	}
	if got := warnings(records()); len(got) != 0 {
		t.Fatalf("End logged %q, want nothing", got)
	}
	if got := endedLines(records(), "test cache"); got != 1 {
		t.Fatalf("End logged %d lines saying the watcher ended, want 1", got)
	}
}

// A watch still starting when End's deadline passes is an ERROR, since End cannot say its watcher
// was ended within it. The watch ends its watcher itself once it arms it, so its consumer is still
// deleted.
func TestAWatchStillStartingAtEndsDeadlineIsAnError(t *testing.T) {
	uri := testnats.URL(t)
	conn, kv := bucket(t, uri)
	held := holdWatch(kv)
	logger, records := jsonLogger(t)
	w := kvwatch.New("test cache", held.handle(), newSeen(), kvwatch.WithLogger(logger))
	w.Start()
	armedWatch(t, held, "the watch to arm its watcher")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	w.End(ctx)
	close(held.release)
	eventually(t, "the late watch to delete its consumer", func() bool { return len(testConsumers(t, conn)) == 0 })
	if got, want := strings.Join(warnings(records()), ", "), "ERROR test cache watcher end found a watch still starting: context deadline exceeded"; got != want {
		t.Fatalf("End logged %q, want %q", got, want)
	}
	// End gave up on the watch, so it cannot say the watcher ended.
	if got := endedLines(records(), "test cache"); got != 0 {
		t.Fatalf("End logged %d lines saying the watcher ended after it gave up on a watch, want none", got)
	}
}

// failingStopKV is heldWatchKV whose watcher's Stop stops the real watcher, so the test leaves no
// consumer behind, and then answers stopErr: nats.go's ErrConnectionDraining, as its Unsubscribe
// answers once the connection's drain has begun (nats.go v1.55.0, nats.go:5492-5494), or its
// ErrDisconnected, as a consumer delete answers when a token renewal's ForceReconnect cuts the
// request (nats.go v1.55.0, nats.go:2667, context.go:68-74).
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

// handle is k as the bus.KeyValue a watcher takes.
func (k failingStopKV) handle() bus.KeyValue { return bus.NewKeyValue(k.legacy, k, k.streams) }

type failingStop struct {
	jetstream.KeyWatcher
	err error
}

func (w failingStop) Stop() error {
	_ = w.KeyWatcher.Stop()
	return w.err
}

// A watch still starting when End gives up on it because the connection was lost arms its watcher
// after End and stops it itself. That stop runs on a connection the drain has gone on without,
// which nats.go refuses as "connection draining" once the connection's drain begins: the consumer
// is left to the server, as End's own are, so the stop is a warning, never an error.
func TestALateWatchAfterALostConnectionIsAWarning(t *testing.T) {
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
	eventually(t, "the late watch's stop to be logged", func() bool { return len(warnings(records())) == 2 })
	lost := "WARN test cache watcher end found a watch still starting: " + bus.ErrConnectionLost.Error()
	late := "WARN test cache watcher's consumer was left to the server: the connection was lost before its delete: " +
		bus.ErrConnectionLost.Error() + ": " + natsgo.ErrConnectionDraining.Error()
	if got, want := strings.Join(warnings(records()), ", "), lost+", "+late; got != want {
		t.Fatalf("End and the late watch logged %q, want %q", got, want)
	}
}

// A DeleteConsumer answered ErrDisconnected during a drain (a token renewal's ForceReconnect cut
// the request) is a lost connection, logged at WARN: the server deletes a consumer whose interest
// is gone on its own. Without ErrDisconnected in lostConnection, it falls to ERROR.
func TestADeleteConsumerAnsweredErrDisconnectedDuringEndIsAWarning(t *testing.T) {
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

// endsWaiting counts the goroutines parked inside End: waiting for a watch, or for another End.
func endsWaiting() int {
	n := 0
	for _, goroutine := range goroutinetest.Traces() {
		header, _, _ := strings.Cut(goroutine, "\n")
		parked := strings.Contains(header, "[select") || strings.Contains(header, "[sync.Mutex.Lock")
		if parked && strings.Contains(goroutine, "kvwatch.(*Watcher).End(") {
			n++
		}
	}
	return n
}

// End may be called more than once, and by two callers at once: the first does the work and every
// caller returns once it has, so a second End beside a first still waiting on a watch never takes
// the first's wake-up.
func TestEndCalledTwiceAtOnceReturnsForBoth(t *testing.T) {
	uri := testnats.URL(t)
	conn, kv := bucket(t, uri)
	held := holdWatch(kv)
	logger, records := jsonLogger(t)
	w := kvwatch.New("test cache", held.handle(), newSeen(), kvwatch.WithLogger(logger))
	w.Start()
	armedWatch(t, held, "the watch to arm its watcher")
	ended := make(chan struct{}, 2)
	for range 2 {
		go func() {
			// Under the test's own context, which has no deadline: each End's return is the fact
			// the row waits for, and only the wait below ends that wait.
			w.End(t.Context())
			ended <- struct{}{}
		}()
	}
	eventually(t, "both Ends to wait for the watch", func() bool { return endsWaiting() == 2 })
	close(held.release)
	for range 2 {
		testwait.Receive(t, "both Ends to return once the watch they waited for had finished", ended)
	}
	if consumers := testConsumers(t, conn); len(consumers) != 0 {
		t.Fatalf("consumers after both Ends = %v, want none", consumers)
	}
	if got := warnings(records()); len(got) != 0 {
		t.Fatalf("End logged %q, want nothing", got)
	}
}

// A delete that fails for any reason but its consumer being gone stays an ERROR: here the bucket's
// stream was deleted under the watcher, so the server answers "stream not found".
func TestAFailedConsumerDeleteAtTheEndIsAnError(t *testing.T) {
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
	w.End(testContext(t))
	if got, want := strings.Join(warnings(records()), ", "), "ERROR test cache watcher end failed: nats: stream not found"; got != want {
		t.Fatalf("End logged %q, want %q", got, want)
	}
}

// End is bounded by its context: against a server that does not answer, it returns at the
// deadline and logs the unanswered delete as an ERROR rather than holding the shutdown.
func TestEndIsBoundedByItsContext(t *testing.T) {
	srv, uri := testnats.Start(t)
	_, kv := bucket(t, uri)
	logger, records := jsonLogger(t)
	// No periodic probe: its read of the stream, in flight on the frozen server, would be a second unanswered wait.
	w := kvwatch.New("test cache", kv, newSeen(), kvwatch.WithLogger(logger), kvwatch.WithStreamProbeInterval(0))
	w.Start()
	eventually(t, "the first scan", w.Ready)

	thaw := srv.Freeze(t)
	t.Cleanup(thaw)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	started := time.Now()
	w.End(ctx)
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("End took %s against an unresponsive server, want it to return at its deadline", elapsed)
	}
	if got, want := strings.Join(warnings(records()), ", "), "ERROR test cache watcher end failed: delete its consumer: context deadline exceeded"; got != want {
		t.Fatalf("End logged %q, want %q", got, want)
	}
	// The stop is still waiting on its delete, so End cannot say the watcher ended.
	if got := endedLines(records(), "test cache"); got != 0 {
		t.Fatalf("End logged %d lines saying the watcher ended while its stop was unanswered, want none", got)
	}
}

// heldStreamRead is a JetStream that holds the one read of the bucket's stream (Stream, the
// STREAM.INFO a watcher reads) that comes first after hold: reached closes as that read begins,
// the read goes on to the server only once the test lets it go (let, which the test's cleanup
// calls too), whatever its context, and returned closes as it returns. Every other read goes
// straight through.
type heldStreamRead struct {
	jetstream.JetStream
	armed                      atomic.Bool
	reached, release, returned chan struct{}
	once                       sync.Once
}

func newHeldStreamRead(t *testing.T, streams jetstream.JetStream) *heldStreamRead {
	h := &heldStreamRead{JetStream: streams,
		reached: make(chan struct{}), release: make(chan struct{}), returned: make(chan struct{})}
	t.Cleanup(h.let)
	return h
}

// hold makes the next read of the stream the one held.
func (h *heldStreamRead) hold() { h.armed.Store(true) }

// let lets the held read go.
func (h *heldStreamRead) let() { h.once.Do(func() { close(h.release) }) }

func (h *heldStreamRead) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	if !h.armed.CompareAndSwap(true, false) {
		return h.JetStream.Stream(ctx, name)
	}
	defer close(h.returned)
	close(h.reached)
	<-h.release
	return h.JetStream.Stream(ctx, name)
}

// probeHeldInFlight starts a watcher of the test bucket on the NATS server at uri whose reads of
// the stream go through a heldStreamRead, waits for its first read to complete, then fires its
// stream probe, whose read is the one held. It returns once that read has begun, with the
// watcher's log and a channel that closes once the probe ends.
func probeHeldInFlight(t *testing.T, uri string) (*kvwatch.Watcher, *heldStreamRead, func() []map[string]any, <-chan struct{}) {
	t.Helper()
	_, kv := bucket(t, uri)
	held := newHeldStreamRead(t, kv.Streams())
	logger, records := jsonLogger(t)
	timers := &pending{}
	w := kvwatch.New("test cache", bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), held), newSeen(),
		kvwatch.WithLogger(logger), kvwatch.WithAfterFunc(timers.afterFunc()))
	w.Start()
	eventually(t, "the first read's completion", w.Following)
	held.hold()
	probe := timers.last(t, probeEvery)
	probed := make(chan struct{})
	go func() {
		defer close(probed)
		probe.fire()
	}()
	wait(t, held.reached, "the probe's read of the stream to begin")
	return w, held, records, probed
}

// parkedInEnd reports whether the goroutine whose id is id is parked in a select inside End's
// work (end): one of its waits, for a watch still starting, a read of the stream or a stop.
func parkedInEnd(id uint64) bool {
	header := fmt.Sprintf("goroutine %d [", id)
	for _, trace := range goroutinetest.Traces() {
		if state, found := strings.CutPrefix(trace, header); found {
			return strings.HasPrefix(state, "select") && strings.Contains(trace, "kvwatch.(*Watcher).end(")
		}
	}
	return false
}

// End waits for a read of the bucket's stream already in flight when End stopped the watcher: the
// probe's read, counted in flight and held here before its send, is the last one the watcher
// makes, since none starts once it is stopped. End stops the watcher's subscription, deleting its
// consumer, before it waits for that read, so the read delays no delete; it returns only after
// the read has returned, so no read of the stream reaches the server after End, and only then
// says the watcher ended.
func TestEndWaitsForAReadOfTheStreamAlreadySent(t *testing.T) {
	w, held, records, probed := probeHeldInFlight(t, testnats.URL(t))
	started := make(chan uint64, 1)
	ended := make(chan struct{})
	var readReturnedFirst atomic.Bool
	go func() {
		started <- goroutinetest.ID()
		// Under the test's own context, which has no deadline: End's return is the fact the row
		// waits for, and only the wait below ends that wait.
		w.End(t.Context())
		select {
		case <-held.returned:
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
	testwait.Quiet(t, "End's return while the probe's read of the bucket's stream was held", ended, 500*time.Millisecond,
		"End's wait for the read and its wait for each stop are the same select in end, so the trace of its goroutine "+
			"shows that End waits but not on what; the read is a real NATS request, which synctest cannot hold, and the "+
			"one later action, letting the read go, is what ends the wait")
	held.let()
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

// End's wait for a read of the bucket's stream is bounded by its context, as its other waits
// are: a read still in flight when End's deadline passes is an ERROR, and End, which cannot say
// that no read of the stream reaches the server after it, logs no line saying the watcher ended.
// Two operations are left unfinished on purpose. The probe's read is held before its send, so it
// cannot answer within End's deadline. The server is frozen once that read is held and before
// End's context starts, so the consumer delete End's stop sends goes unanswered too: End waits
// for its stops within the same context before it waits for the read, and a delete on a server
// that answers may return at once or use up the deadline, which would make the row depend on how
// fast the server answers. Frozen, the delete uses up the deadline every time, and End logs both
// ERRORs in the order it waits: the delete's, then the read's.
func TestAReadOfTheStreamStillInFlightAtEndsDeadlineIsAnError(t *testing.T) {
	srv, uri := testnats.Start(t)
	w, _, records, _ := probeHeldInFlight(t, uri)

	thaw := srv.Freeze(t)
	t.Cleanup(thaw)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	started := time.Now()
	w.End(ctx)
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("End took %s against a frozen server with a read of the stream held, want it to return at its deadline", elapsed)
	}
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
