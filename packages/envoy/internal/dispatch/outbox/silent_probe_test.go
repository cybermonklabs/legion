package outbox

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

type heldProbe struct {
	silentConnection
	held          atomic.Bool
	asked, answer chan struct{}
	answered      bool
}

func newHeldProbe() *heldProbe {
	return &heldProbe{asked: make(chan struct{}, 1), answer: make(chan struct{})}
}

func (p *heldProbe) WindowUntil(deadline func() time.Time) bus.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

func (p *heldProbe) Probe(timeout time.Duration) error {
	if p.held.CompareAndSwap(false, true) {
		p.asked <- struct{}{}
		<-p.answer
	}
	if p.answered {
		return nil
	}
	return p.silentConnection.Probe(timeout)
}

type failsNextAcquire struct {
	storetest.StatementArgsRecorder
	armed  atomic.Bool
	asked  atomic.Int32
	second chan struct{}
}

func (f *failsNextAcquire) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if !f.armed.Load() {
		return ctx
	}
	switch f.asked.Add(1) {
	case 1:
		ended, cancel := context.WithDeadline(ctx, time.Time{})
		cancel()
		return ended
	case 2:
		close(f.second)
	}
	return ctx
}

func (*failsNextAcquire) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {
}

func appendMessage(t *testing.T, database *store.Store, issue string) {
	t.Helper()
	appendEvent(t, database, events.NewBroker(), model.Event{
		IssueKey: new(issue), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: uuid.NewString(), IssueKey: new(issue), Body: "sent on a silent connection"},
	})
}

func messageToSend(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	appendMessage(t, database, "T-1")
	return database
}

func scanUntilItsProbe(ctx context.Context, t *testing.T, database *store.Store, publisher *heldProbe) (*Outbox, <-chan scanEnd) {
	t.Helper()
	outbox := holding(t, Deps{Store: database, Publisher: publisher})
	scanned := make(chan scanEnd, 1)
	go func() { scanned <- outbox.scan(ctx, unfenced{}) }()
	testwait.Receive(t, "the batch to probe its silent connection", publisher.asked)
	return outbox, scanned
}

// TestAScanThatEndsWaitsForNoProbeOfItsBatches ends a scan while its batch's probe of a silent
// connection has no answer. The scan returns without one, so a publisher that has lost NATS gives
// its hold up without waiting out the probe's own limit.
func TestAScanThatEndsWaitsForNoProbeOfItsBatches(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		ended    string
		end      func(t *testing.T, database *store.Store, outbox *Outbox, stop context.CancelFunc)
		natsLost bool
	}{
		{"by a shutdown", func(_ *testing.T, _ *store.Store, _ *Outbox, stop context.CancelFunc) { stop() }, false},
		{"by another batch that found NATS lost", func(t *testing.T, database *store.Store, outbox *Outbox, _ context.CancelFunc) {
			seedSecondIssue(t, database, "T-2")
			appendMessage(t, database, "T-2")
			outbox.wake <- struct{}{}
		}, true},
	} {
		t.Run(row.ended, func(t *testing.T) {
			t.Parallel()
			ctx, stop := context.WithCancel(poolguard.WithTransactionTracking(testwait.Context(t)))
			defer stop()
			publisher := newHeldProbe()
			defer close(publisher.answer)
			database := messageToSend(t)
			outbox, scanned := scanUntilItsProbe(ctx, t, database, publisher)

			row.end(t, database, outbox, stop)

			if got := testwait.Receive(t, "the scan to return with the probe unanswered", scanned); got.fenced || got.natsLost != row.natsLost {
				t.Fatalf("the scan ended %+v, want NATS lost %t and no lost hold", got, row.natsLost)
			}
		})
	}
}

// TestAScanAnotherBatchsFailureEndsStillNamesNATSLost fails a second batch on the database while
// the first batch's probe of a silent connection is out, which ends both. The scan takes the
// probe's answer before it returns, so the publisher hands over at once and not a scan later.
func TestAScanAnotherBatchsFailureEndsStillNamesNATSLost(t *testing.T) {
	t.Parallel()
	requireEndOnceAnotherBatchFails(t, newHeldProbe(), scanEnd{natsLost: true, failed: true})
}

// TestAScanAnotherBatchsFailureEndsNamesNoNATSLostWhereItsProbeSucceeds ends a scan in the same way,
// with a connection that answers the late probe. The scan names the failure alone.
func TestAScanAnotherBatchsFailureEndsNamesNoNATSLostWhereItsProbeSucceeds(t *testing.T) {
	t.Parallel()
	publisher := newHeldProbe()
	publisher.answered = true
	requireEndOnceAnotherBatchFails(t, publisher, scanEnd{failed: true})
}

func requireEndOnceAnotherBatchFails(t *testing.T, publisher *heldProbe, want scanEnd) {
	t.Helper()
	ctx := poolguard.WithTransactionTracking(testwait.Context(t))
	answer := sync.OnceFunc(func() { close(publisher.answer) })
	defer answer()
	tracer := &failsNextAcquire{second: make(chan struct{})}
	outbox, scanned := scanUntilItsProbe(ctx, t, tracedStore(t, messageToSend(t), tracer), publisher)

	tracer.armed.Store(true)
	outbox.wake <- struct{}{}
	testwait.Receive(t, "the first batch to ask for the connection of its record with its probe unanswered", tracer.second)
	answer()

	if got := testwait.Receive(t, "the scan to return", scanned); got != want {
		t.Fatalf("the scan ended %+v, want %+v", got, want)
	}
}

// TestABatchThatLostNATSAndTheHoldEndsItsScanAsNATSLost gives the hold to another process while the
// batch's probe is out, and then fails the probe. The batch's record finds the hold gone, and the
// scan still ends as NATS lost.
func TestABatchThatLostNATSAndTheHoldEndsItsScanAsNATSLost(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(testwait.Context(t))
	publisher := newHeldProbe()
	fail := sync.OnceFunc(func() { close(publisher.answer) })
	defer fail()
	database := messageToSend(t)
	_, scanned := scanUntilItsProbe(ctx, t, database, publisher)

	holdRow(t, database, uuid.New())
	fail()

	if got := testwait.Receive(t, "the scan to return", scanned); got.fenced || !got.natsLost {
		t.Fatalf("the scan ended %+v, want NATS lost and no lost hold", got)
	}
}

// TestAHolderThatLostNATSAndItsHoldInOneScanNamesNATS passes the hold's deadline while a batch's
// probe is out, and then fails the probe, so one scan finds both. The holder names NATS lost, on
// which the process probes its connection before it takes the hold again.
func TestAHolderThatLostNATSAndItsHoldInOneScanNamesNATS(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithCancel(poolguard.WithTransactionTracking(testwait.Context(t)))
	defer stop()
	publisher := newHeldProbe()
	fail := sync.OnceFunc(func() { close(publisher.answer) })
	defer fail()
	database := messageToSend(t)
	outbox := New(Deps{Store: database, Publisher: publisher})
	fake := clocktest.New(time.Now().Add(stagedAhead))
	outbox.holdClock = fake
	hold, _ := outbox.tryHold(ctx)
	if hold == nil {
		t.Fatal("the outbox did not take the free publisher hold")
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })
	stagePublisherHold(t, database, outbox.instance)
	served := make(chan holdEnd, 1)
	go func() { served <- outbox.serve(ctx, hold, nil) }()
	testwait.Receive(t, "the batch to probe its silent connection", publisher.asked)

	fake.Advance(publisherHoldOptions.TTL)
	testwait.Receive(t, "the hold to pass its deadline", hold.Lost())
	testwait.Returns(t, "the scan to look at the hold after its deadline", func() {
		for range 3 {
			outbox.wake <- struct{}{}
		}
	})
	fail()

	if end := testwait.Receive(t, "the holder to stop serving", served); end != natsLost {
		t.Fatalf("the holder gave the publisher hold up for %q, want %q", end, natsLost)
	}
}
