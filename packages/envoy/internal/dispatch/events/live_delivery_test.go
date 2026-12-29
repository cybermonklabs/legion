package events

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

func deliverySample(t *testing.T, registry *metrics.Registry, sample string) float64 {
	t.Helper()
	for line := range strings.SplitSeq(string(registry.Text(LiveDeliveryMetric, LiveDeliveryBeforeStartMetric, LiveDeliveryUnstampedMetric, LiveDeliveryUntimedMetric, abandonedStampsMetric)), "\n") {
		if value, found := strings.CutPrefix(line, sample+" "); found {
			read, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("the sample %q: %v", line, err)
			}
			return read
		}
	}
	return 0
}

func delivered(t *testing.T, registry *metrics.Registry, path DeliveryPath, le string) float64 {
	t.Helper()
	return deliverySample(t, registry, fmt.Sprintf(`%s_bucket{path=%q,le=%q}`, LiveDeliveryMetric, string(path), le))
}

func abandoned(t *testing.T, registry *metrics.Registry, reason string) float64 {
	t.Helper()
	return deliverySample(t, registry, fmt.Sprintf(`%s{reason=%q}`, abandonedStampsMetric, reason))
}

type stampLine struct {
	mu     sync.Mutex
	down   bool
	silent chan struct{}
	heard  []*LiveDelivery
	sends  chan int
}

func (l *stampLine) Exec(ctx context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if silent := l.silent; silent != nil {
		l.mu.Unlock()
		defer l.mu.Lock()
		l.sends <- len(args[0].([]string))
		select {
		case <-ctx.Done():
			return pgconn.CommandTag{}, ctx.Err()
		case <-silent:
			return pgconn.CommandTag{}, errors.New("the connection ended")
		}
	}
	defer func() { l.sends <- len(args[0].([]string)) }()
	if l.down {
		return pgconn.CommandTag{}, errors.New("the database is down")
	}
	for _, payload := range args[0].([]string) {
		for _, delivery := range l.heard {
			delivery.Heard(payload)
		}
	}
	return pgconn.CommandTag{}, nil
}

func (l *stampLine) answerNothing(until chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.silent = until
}

func (l *stampLine) cut(down bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.down = down
}

type deliveryRig struct {
	clock   *clocktest.Fake
	writer  *Broker
	written *metrics.Registry
	reader  *LiveDelivery
	read    *metrics.Registry
	line    *stampLine
	stop    context.CancelFunc
	stopped chan struct{}
	writing *LiveDelivery
}

func newDeliveryRig(t *testing.T, bound int) *deliveryRig {
	t.Helper()
	fake := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	rig := &deliveryRig{clock: fake, writer: NewBroker(), written: metrics.New(), read: metrics.New(), stopped: make(chan struct{})}
	rig.writing, rig.reader = NewLiveDelivery(rig.written, fake), NewLiveDelivery(rig.read, fake)
	rig.writing.bound, rig.reader.bound = bound, bound
	rig.writer.TimeDeliveries(rig.writing)
	rig.line = &stampLine{heard: []*LiveDelivery{rig.reader}, sends: make(chan int, 1000)}
	rig.reader.Listening()
	ctx, stop := context.WithCancel(context.Background())
	rig.stop = stop
	go func() {
		defer close(rig.stopped)
		rig.writing.Run(ctx, rig.line)
	}()
	t.Cleanup(rig.end)
	return rig
}

func (r *deliveryRig) end() {
	r.stop()
	<-r.stopped
}

func (r *deliveryRig) send(t *testing.T, after time.Duration) {
	t.Helper()
	r.clock.AwaitArmedAt(t, "the sender's next send", r.clock.Now().Add(after))
	r.clock.Advance(after)
	testwait.Receive(t, "the commit times to be sent", r.line.sends)
}

// A delivery is observed at the time between its event's commit on the writing process and the
// delivery, on its own path, whether it comes after its event's commit time or before it.
func TestALiveDeliveryIsObservedAtItsTimeSinceTheCommit(t *testing.T) {
	t.Parallel()
	rig := newDeliveryRig(t, liveDeliveryBound)
	created := rig.clock.Now()
	rig.writer.Publish(model.Event{ID: 1, Type: "issue.created"})
	rig.reader.Delivered(DeliveredSocket, 1, created, rig.clock.Now().Add(40*time.Millisecond))
	if got := delivered(t, rig.read, DeliveredSocket, "+Inf"); got != 0 {
		t.Fatalf("a delivery whose commit time has not come was observed %g times", got)
	}
	rig.send(t, stampSendEvery)
	if got := delivered(t, rig.read, DeliveredSocket, "0.05") - delivered(t, rig.read, DeliveredSocket, "0.025"); got != 1 {
		t.Errorf("the 40 ms delivery is in its bucket %g times, want once\n%s", got, rig.read.Text(LiveDeliveryMetric))
	}

	rig.writer.Committed(model.Event{ID: 2, Type: "issue.created"})
	committed := rig.clock.Now()
	rig.send(t, stampSendEvery)
	rig.reader.Delivered(DeliveredBus, 2, created, committed.Add(7*time.Second))
	if got := delivered(t, rig.read, DeliveredBus, "7.5") - delivered(t, rig.read, DeliveredBus, "5"); got != 1 {
		t.Errorf("the 7 s delivery is in its bucket %g times, want once\n%s", got, rig.read.Text(LiveDeliveryMetric))
	}
	for _, path := range DeliveryPaths {
		if got := delivered(t, rig.read, path, "+Inf"); got != 1 {
			t.Errorf("the path %s holds %g deliveries, want 1", path, got)
		}
	}
}

// A delivery up to the clock allowance before its event's commit time took no time. An earlier one says
// that the commit time is wrong, so it is counted and is in no bucket, whichever of the two came first.
func TestADeliveryFromBeforeItsCommitTimeIsNotAFastOne(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	registry := metrics.New()
	delivery := NewLiveDelivery(registry, fake)
	committed := fake.Now()
	stamp := func(id int64) string { return fmt.Sprintf("[[%d,%d]]", committed.UnixMicro(), id) }
	within, before := committed.Add(-clockAllowance), committed.Add(-clockAllowance-time.Microsecond)
	delivery.Heard(stamp(1))
	delivery.Delivered(DeliveredSocket, 1, before, within)
	delivery.Delivered(DeliveredSocket, 1, before, before)
	delivery.Delivered(DeliveredBus, 2, before, before)
	delivery.Heard(stamp(2))
	if all, fast := delivered(t, registry, DeliveredSocket, "+Inf"), delivered(t, registry, DeliveredSocket, "0.005"); all != 1 || fast != 1 {
		t.Errorf("%g socket deliveries are observed and %g are within 5 ms, want the one within the allowance", all, fast)
	}
	if got := delivered(t, registry, DeliveredBus, "+Inf"); got != 0 {
		t.Errorf("%g bus deliveries are observed, want none", got)
	}
	for _, path := range DeliveryPaths {
		if got := deliverySample(t, registry, fmt.Sprintf(`%s{path=%q,reason="before_commit"}`, LiveDeliveryUntimedMetric, string(path))); got != 1 {
			t.Errorf("%g deliveries on the path %s are counted as before their commit, want 1", got, path)
		}
	}
}

// A delivery whose event's commit time never comes is above every limit after a minute and counted as
// such, and is not counted as one from before the start. One of an event created before the process first listened is
// timed from created_at and counted as such, though the process listens again later.
func TestADeliveryWithNoCommitTimeCanFailALimitAndNeverPassOne(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	registry := metrics.New()
	delivery := NewLiveDelivery(registry, fake)
	began := fake.Now()
	delivery.Listening()
	delivery.Delivered(DeliveredSocket, 1, began, began)
	delivery.Delivered(DeliveredSocket, 2, began.Add(-3*time.Second), began.Add(time.Second))
	fake.Advance(stampWait - time.Nanosecond)
	delivery.Listening()
	delivery.giveUpOverdue()
	if got := delivered(t, registry, DeliveredSocket, "+Inf"); got != 0 {
		t.Fatalf("%g deliveries were observed within the minute their commit times have", got)
	}
	fake.Advance(time.Nanosecond)
	delivery.giveUpOverdue()
	if got := delivered(t, registry, DeliveredSocket, "+Inf") - delivered(t, registry, DeliveredSocket, "60"); got != 1 {
		t.Errorf("%g deliveries are above 60 s, want the one whose commit time was lost\n%s", got, registry.Text(LiveDeliveryMetric))
	}
	if got := delivered(t, registry, DeliveredSocket, "4") - delivered(t, registry, DeliveredSocket, "3"); got != 1 {
		t.Errorf("%g deliveries are between 3 and 4 s, want the one timed from created_at\n%s", got, registry.Text(LiveDeliveryMetric))
	}
	if got := deliverySample(t, registry, LiveDeliveryBeforeStartMetric+`{path="socket"}`); got != 1 {
		t.Errorf("%g deliveries are counted as from before the start, want 1", got)
	}
	if got := deliverySample(t, registry, LiveDeliveryUnstampedMetric+`{path="socket"}`); got != 1 {
		t.Errorf("%g deliveries are counted as without a commit time, want 1", got)
	}
	if len(delivery.events) != 0 || len(delivery.mentioned) != 0 || delivery.waiting != 0 {
		t.Errorf("after the minute %d events, %d mentions and %d deliveries are still held", len(delivery.events), len(delivery.mentioned), delivery.waiting)
	}
}

// While the database refuses the sends, the unsent commit times stay at their bound and each one
// past it is counted. The kept ones are sent once it answers, and those left at the end are counted.
func TestTheUnsentCommitTimesStayBounded(t *testing.T) {
	t.Parallel()
	rig := newDeliveryRig(t, 3)
	rig.line.cut(true)
	commit := func(ids ...int64) {
		for _, id := range ids {
			rig.writer.Publish(model.Event{ID: id, Type: "issue.created"})
		}
	}
	held := func() int {
		rig.writing.mu.Lock()
		defer rig.writing.mu.Unlock()
		return len(rig.writing.unsent)
	}
	commit(1, 2, 3, 4, 5)
	rig.send(t, stampSendEvery)
	commit(6)
	if got, full := held(), abandoned(t, rig.written, "backlog_full"); got != 3 || full != 3 {
		t.Fatalf("6 commits past a bound of 3 hold %d commit times and count %g as abandoned, want 3 and 3", got, full)
	}
	rig.line.cut(false)
	rig.send(t, stampSendRetry)
	at := rig.clock.Now()
	for id := range int64(3) {
		rig.reader.Delivered(DeliveredSocket, id+1, at, at)
	}
	if got := delivered(t, rig.read, DeliveredSocket, "1.5"); got != 3 {
		t.Errorf("%g deliveries found their commit times after the database answered again, want 3", got)
	}

	rig.clock.AwaitArmedAt(t, "the sender's next send", at.Add(stampSendEvery))
	rig.line.cut(true)
	commit(7, 8)
	rig.end()
	rig.writing.SendLast(context.Background(), rig.line)
	if got := abandoned(t, rig.written, "shutdown"); got != 2 {
		t.Errorf("%g commit times are counted as abandoned at shutdown, want 2", got)
	}
}

// A send that the database does not answer ends with the process's context, so it holds no connection
// through the shutdown. The last send, after the last commit, carries what is left.
func TestTheLastCommitTimesAreSentAtShutdown(t *testing.T) {
	t.Parallel()
	rig := newDeliveryRig(t, liveDeliveryBound)
	over := make(chan struct{})
	t.Cleanup(func() { close(over) })
	rig.line.answerNothing(over)
	committed := rig.clock.Now()
	rig.writer.Publish(model.Event{ID: 1, Type: "issue.created"})
	rig.send(t, stampSendEvery)
	rig.stop()
	testwait.Receive(t, "the sender to end with its context", rig.stopped)

	rig.line.answerNothing(nil)
	rig.writing.SendLast(context.Background(), rig.line)
	rig.reader.Delivered(DeliveredSocket, 1, committed, committed)
	if got := delivered(t, rig.read, DeliveredSocket, "0.005"); got != 1 {
		t.Errorf("%g deliveries found the commit time sent at shutdown, want 1", got)
	}
	if got := abandoned(t, rig.written, "shutdown"); got != 0 {
		t.Errorf("%g commit times are counted as abandoned, want 0", got)
	}
}

// A process that hears no commit times holds at most its bound of events and of waiting deliveries,
// and observes each one past it above every limit at once. A notice it cannot read changes nothing.
func TestTheWaitingDeliveriesStayBounded(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	registry := metrics.New()
	delivery := NewLiveDelivery(registry, fake)
	delivery.bound = 2
	at := fake.Now()
	delivery.Delivered(DeliveredBus, 1, at, at)
	delivery.Delivered(DeliveredBus, 1, at, at)
	delivery.Delivered(DeliveredBus, 1, at, at)
	if got := delivered(t, registry, DeliveredBus, "+Inf"); got != 1 || delivery.waiting != 2 {
		t.Fatalf("3 deliveries at a bound of 2: %g observed and %d waiting, want 1 and 2", got, delivery.waiting)
	}
	delivery.Heard(`[[1,2],[1,3]]`)
	delivery.Heard(`[[1`)
	if len(delivery.events) != 2 || len(delivery.mentioned) != 2 || delivery.waiting != 0 {
		t.Errorf("3 events at a bound of 2: %d events, %d mentions and %d deliveries held, want 2, 2 and 0", len(delivery.events), len(delivery.mentioned), delivery.waiting)
	}
	if above := delivered(t, registry, DeliveredBus, "+Inf") - delivered(t, registry, DeliveredBus, "60"); above != 3 {
		t.Errorf("%g deliveries are above 60 s, want all 3", above)
	}
}

// The commit times cross from one process to another on Postgres: more events than one notice
// holds, committed on one, are each timed from their commit on the other.
func TestCommitTimesReachAnotherProcess(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	registry := metrics.New()
	reader := NewLiveDelivery(registry, clock.Real())
	listening := make(chan struct{})
	hub := &pglisten.Hub{Owner: "test", Dial: func(ctx context.Context) (*pgx.Conn, error) {
		return database.Pool.Dedicated(ctx, "live-delivery-test")
	}}
	hub.Handle(CommitStampsChannel, reader.Heard)
	hub.OnConnected(func() { reader.Listening(); close(listening) })
	ctx, stop := context.WithCancel(context.Background())
	var loops sync.WaitGroup
	defer loops.Wait()
	defer stop()
	loops.Go(func() { hub.Run(ctx) })
	testwait.Receive(t, "the second process to listen", listening)

	broker, writing := NewBroker(), NewLiveDelivery(metrics.New(), clock.Real())
	broker.TimeDeliveries(writing)
	loops.Go(func() { writing.Run(ctx, database.Pool) })
	const written = 2*stampsPerNotice + 1
	created := time.Now()
	committed := make([]model.Event, written)
	for i := range committed {
		committed[i] = model.Event{ID: int64(9_000_000_000_000_000_000) + int64(i), Type: "issue.created"}
	}
	broker.Committed(committed...)
	at := time.Now().Add(20 * time.Second)
	for _, event := range committed {
		reader.Delivered(DeliveredSocket, event.ID, created, at)
	}
	testwait.Until(t, "each delivery to be timed from its commit", func() (string, bool) {
		timed := delivered(t, registry, DeliveredSocket, "30") - delivered(t, registry, DeliveredSocket, "15")
		return fmt.Sprintf("%g of %d", timed, written), timed == written
	})
}
