package outbox

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

type heldProbe struct {
	silentConnection
	held          atomic.Bool
	asked, answer chan struct{}
	answered      bool
	changed       chan struct{}
	disconnected  bool
}

func newHeldProbe() *heldProbe {
	return &heldProbe{asked: make(chan struct{}, 1), answer: make(chan struct{})}
}

func (p *heldProbe) WindowUntil(deadline func() time.Time) envoybustest.Sender {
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

func (p *heldProbe) ConnectionChanged() <-chan struct{} { return p.changed }

func (p *heldProbe) Connected() bool { return !p.disconnected }

type heldProbes struct {
	silentConnection
	asked chan chan error
}

func (p *heldProbes) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

func (p *heldProbes) Probe(time.Duration) error {
	answer := make(chan error)
	p.asked <- answer
	return <-answer
}

type failsNextAcquire struct {
	statementTracer
	armed atomic.Bool
	asked atomic.Int32
	later chan struct{}
}

func newFailsNextAcquire() *failsNextAcquire {
	return &failsNextAcquire{later: make(chan struct{}, 2)}
}

func (f *failsNextAcquire) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if !f.armed.Load() {
		return ctx
	}
	if f.asked.Add(1) == 1 {
		ended, cancel := context.WithDeadline(ctx, time.Time{})
		cancel()
		return ended
	}
	select {
	case f.later <- struct{}{}:
	default:
	}
	return ctx
}

func (*failsNextAcquire) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {
}

func appendMessage(t *testing.T, database *store.Store, issue string) {
	t.Helper()
	appendEvent(t, database, events.NewBroker(), model.Event{
		IssueKey: new(issue), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new(issue), Body: "sent on a silent connection"}},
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

// TestAScanAnotherBatchsFailureEndsNamesNoNATSLostOnceItsConnectionIsReplaced ends a scan in the same
// way and changes the client's connection before the late probe of the old one fails. The scan names
// NATS lost only while the client has no connection again.
func TestAScanAnotherBatchsFailureEndsNamesNoNATSLostOnceItsConnectionIsReplaced(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		client       string
		disconnected bool
		want         scanEnd
	}{
		{"connected again", false, scanEnd{failed: true}},
		{"still disconnected", true, scanEnd{natsLost: true, failed: true}},
	} {
		t.Run(row.client, func(t *testing.T) {
			t.Parallel()
			publisher := newHeldProbe()
			publisher.changed, publisher.disconnected = make(chan struct{}), row.disconnected
			requireEndOnceAnotherBatchFails(t, publisher, row.want)
		})
	}
}

// TestAScanNamesNATSLostWhicheverOfItsLateProbesFails ends a scan while the probes of two batches are
// out, and then fails one of them and answers the other. The batches record one after the other, so
// the SQL of the first record says which of them ends first. A record that is out of time before it
// has a connection sends no SQL, and the rows then differ in nothing that the scan's end depends on.
func TestAScanNamesNATSLostWhicheverOfItsLateProbesFails(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		fails string
		ended int
	}{
		{"the first batch to end", 0},
		{"the last batch to end", 1},
	} {
		t.Run(row.fails, func(t *testing.T) {
			t.Parallel()
			ctx := poolguard.WithTransactionTracking(testwait.Context(t))
			database := messageToSend(t)
			var firstEvent int64
			if err := database.Pool.QueryRow(ctx, `select max(id) from events`).Scan(&firstEvent); err != nil {
				t.Fatalf("read the first batch's event: %v", err)
			}
			publisher := &heldProbes{asked: make(chan chan error)}
			tracer := newFailsNextAcquire()
			outbox := holding(t, Deps{Store: tracedStore(t, database, tracer), Publisher: publisher})
			scanned := make(chan scanEnd, 1)
			go func() { scanned <- outbox.scan(ctx, unfenced{}) }()
			first := testwait.Receive(t, "the first batch to probe its silent connection", publisher.asked)
			seedSecondIssue(t, database, "T-2")
			appendMessage(t, database, "T-2")
			outbox.wake <- struct{}{}
			second := testwait.Receive(t, "the second batch to probe its silent connection", publisher.asked)

			tracer.armed.Store(true)
			outbox.wake <- struct{}{}
			testwait.Receive(t, "one batch to ask for the connection of its record with its probe unanswered", tracer.later)
			testwait.Receive(t, "the other batch to ask for the connection of its record with its probe unanswered", tracer.later)
			ended := []chan error{first, second}
			records := tracer.matching(batchRecord)
			if len(records) == 0 && len(tracer.matching("event_record_hold")) != 0 {
				t.Fatal("a record was sent but none matched the batch-record marker")
			}
			if len(records) > 0 && !slices.Contains(records[0].args[2].([]int64), firstEvent) {
				slices.Reverse(ended)
			}
			ended[row.ended] <- publisher.silentConnection.Probe(0)
			close(ended[1-row.ended])

			if got, want := testwait.Receive(t, "the scan to return", scanned), (scanEnd{natsLost: true, failed: true}); got != want {
				t.Fatalf("the scan ended %+v, want %+v", got, want)
			}
		})
	}
}

func requireEndOnceAnotherBatchFails(t *testing.T, publisher *heldProbe, want scanEnd) {
	t.Helper()
	ctx := poolguard.WithTransactionTracking(testwait.Context(t))
	answer := sync.OnceFunc(func() { close(publisher.answer) })
	defer answer()
	tracer := newFailsNextAcquire()
	outbox, scanned := scanUntilItsProbe(ctx, t, tracedStore(t, messageToSend(t), tracer), publisher)

	tracer.armed.Store(true)
	outbox.wake <- struct{}{}
	testwait.Receive(t, "the first batch to ask for the connection of its record with its probe unanswered", tracer.later)
	if publisher.changed != nil {
		close(publisher.changed)
	}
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

// replacedAtItsProbe is a heldProbe that takes each send once its connection has been replaced, and
// reports no change after that one.
type replacedAtItsProbe struct{ *heldProbe }

func (p replacedAtItsProbe) ConnectionChanged() <-chan struct{} {
	if connectionReplaced(p.changed) {
		return nil
	}
	return p.changed
}

func (p replacedAtItsProbe) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

func (p replacedAtItsProbe) PublishAsync(item contracts.Envelope) <-chan error {
	if connectionReplaced(p.changed) {
		return answered(nil)
	}
	return p.heldProbe.PublishAsync(item)
}

// TestAHolderWhoseConnectionIsReplacedWhileItsProbeIsOutKeepsTheHold replaces the connection while a
// batch's probe of the old one is out, and then fails the probe. The holder keeps the hold. The one
// wake of the new connection is spent while the batch still holds the event, and the event that the
// batch then releases must go out with no other.
func TestAHolderWhoseConnectionIsReplacedWhileItsProbeIsOutKeepsTheHold(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithCancel(poolguard.WithTransactionTracking(testwait.Context(t)))
	defer stop()
	publisher := replacedAtItsProbe{newHeldProbe()}
	publisher.changed = make(chan struct{})
	fail := sync.OnceFunc(func() { close(publisher.answer) })
	defer fail()
	database := messageToSend(t)
	tracer := &statementTracer{}
	outbox := New(Deps{Store: tracedStore(t, database, tracer), Publisher: publisher})
	outbox.clock, outbox.holdClock = clocktest.New(time.Time{}), clocktest.New(time.Now().Add(stagedAhead))
	hold := takeHold(t, outbox)
	stagePublisherHold(t, database, outbox.instance)
	served := make(chan holdEnd, 1)
	go func() { served <- outbox.serve(ctx, hold, nil) }()
	testwait.Receive(t, "the batch to probe its silent connection", publisher.asked)

	close(publisher.changed)
	outbox.wake <- struct{}{}
	testwait.Until(t, "the new connection's wake to be spent on a read beside the batch", func() (int, bool) {
		reads := len(tracer.matching(readBatchSQL))
		return reads, reads == 2
	})
	fail()

	waitFor(t, "the released event published on the new connection", func() bool {
		select {
		case end := <-served:
			t.Fatalf("the holder gave the publisher hold up for %q, though its client has a new connection", end)
		default:
		}
		return unpublishedCount(t, database) == 0
	})
	stop()
	if end := testwait.Receive(t, "the holder to stop serving", served); end != stopping {
		t.Fatalf("the holder gave the publisher hold up for %q, want %q", end, stopping)
	}
}
