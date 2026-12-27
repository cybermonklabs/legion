package delivery

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/testwait"
)

const stopContextBudget = time.Second

type endedByHand struct {
	context.Context
	done      chan struct{}
	recorded  chan struct{}
	record    sync.Once
	scheduled []func()
}

func newEndedByHand() *endedByHand {
	return &endedByHand{Context: context.Background(), done: make(chan struct{}), recorded: make(chan struct{})}
}

func (p *endedByHand) Done() <-chan struct{} { return p.done }

func (p *endedByHand) Err() error {
	select {
	case <-p.done:
		return context.Canceled
	default:
		return nil
	}
}

func (p *endedByHand) AfterFunc(f func()) func() bool {
	p.scheduled = append(p.scheduled, f)
	p.record.Do(func() { close(p.recorded) })
	return func() bool { return false }
}

func (p *endedByHand) end() { close(p.done) }

type stopContextRow struct {
	parent       *endedByHand
	clock        *clocktest.Fake
	stopping     context.Context
	arm, release func()
	deadline     time.Time
}

func newStopContextRow(t *testing.T) stopContextRow {
	t.Helper()
	clock := fakeIntakeClock()
	row := stopContextRow{parent: newEndedByHand(), clock: clock, deadline: clock.Now().Add(stopContextBudget)}
	row.stopping, row.arm, row.release = stopContext(row.parent, row.clock, stopContextBudget)
	if n := len(row.parent.scheduled); n != 1 {
		t.Fatalf("stopContext scheduled %d functions at its ctx's end, want one: the callback of its context.AfterFunc", n)
	}
	return row
}

func (row stopContextRow) callback() {
	row.parent.scheduled[0]()
	synctest.Wait()
}

func (row stopContextRow) requireArmed(t *testing.T, when string, want int) {
	t.Helper()
	requireDeadlines(t, when, row.clock.Armed(), want, row.deadline)
}

func requireDeadlines(t *testing.T, when string, armed []time.Time, want int, deadline time.Time) {
	t.Helper()
	if len(armed) != want || slices.ContainsFunc(armed, func(at time.Time) bool { return !at.Equal(deadline) }) {
		t.Fatalf("%s: the clock holds %d deadline(s) %v, want %d, each at %v, the budget (%s) from the clock's start",
			when, len(armed), armed, want, deadline, stopContextBudget)
	}
}

func (row stopContextRow) requireStopping(t *testing.T, when string, ended bool) {
	t.Helper()
	if err := row.stopping.Err(); ended != errors.Is(err, context.Canceled) {
		t.Fatalf("%s: the stop's context reads %v, want it ended by release (context.Canceled): %t", when, err, ended)
	}
}

func TestAStopIsArmedOneDeadlineByWhicheverOfItsCtxsEndAndRunArmsItFirst(t *testing.T) {
	t.Parallel()
	t.Run("run arms the deadline before the function scheduled at ctx's end runs", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			row := newStopContextRow(t)
			row.parent.end()
			row.arm()
			row.requireArmed(t, "once ctx ended and run armed its stop's deadline, before the function scheduled at ctx's end ran", 1)
			row.callback()
			row.requireArmed(t, "once the function scheduled at ctx's end ran after run had armed the deadline", 1)
			row.requireStopping(t, "before release, with the deadline not reached", false)
			row.release()
			row.requireStopping(t, "once release ran", true)
			row.requireArmed(t, "once release ran: the armed deadline stays, a timer that calls the cancel release ran", 1)
		})
	})
	t.Run("release runs before the function scheduled at ctx's end", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			row := newStopContextRow(t)
			row.parent.end()
			row.release()
			row.requireArmed(t, "once ctx ended and release ran before the function scheduled at ctx's end", 0)
			row.requireStopping(t, "once release ran", true)
			row.callback()
			row.requireArmed(t, "once the function scheduled at ctx's end ran after release", 0)
		})
	})
	t.Run("release with ctx not ended", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			row := newStopContextRow(t)
			row.release()
			row.requireArmed(t, "once release ran with ctx not ended", 0)
			row.requireStopping(t, "once release ran", true)
		})
	})
}

func TestARunArmsItsStopDeadlineBeforeTheFunctionScheduledAtItsCtxsEndRuns(t *testing.T) {
	t.Parallel()
	tuning := tuningFor(t)
	tuning.stopBudget = stopContextBudget
	stopClock := fakeIntakeClock()
	deadline := stopClock.Now().Add(stopContextBudget)
	readings := make(chan []time.Time, 1)
	armed := sync.OnceFunc(func() { readings <- stopClock.Armed() })
	tuning.stopArmed.Store(&armed)
	client := intakeTestClient(t)
	wanted := deliveryConsumerConfig(tuning)
	wanted.DeliverSubject = client.DeliveryConsumer().NewInbox()
	durable := newHeldDurable(tuning, client, client.DeliveryConsumer(), nil, func(*intakeTuning) envoybus.ConsumerConfig { return wanted },
		intakeKeyWithoutWindow, func(*intakeDelivery, intakeMessage) {})
	durable.clock, durable.holdClock = stopClock, fakeIntakeClock()
	if _, err := durable.subscribe(wanted.DeliverSubject); err != nil {
		t.Fatalf("subscribe at %s: %v", wanted.DeliverSubject, err)
	}
	durable.subject = wanted.DeliverSubject
	parent := newEndedByHand()
	end := sync.OnceFunc(parent.end)
	done := make(chan struct{})
	go func() {
		defer close(done)
		durable.run(parent)
	}()
	t.Cleanup(func() {
		end()
		testwait.Receive(t, "run to return once its ctx ended", done)
	})
	testwait.Receive(t, "run to schedule its stop's arm at its ctx's end (stopContext)", parent.recorded)
	end()
	got := testwait.Receive(t, "run's stop to arm its give-up (intakeTuning.stopArmed)", readings)
	requireDeadlines(t, "as run's stop began, before the function scheduled at its ctx's end ran", got, 1, deadline)
}
