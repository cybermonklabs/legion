package delivery

import (
	"context"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const stopContextBudget = time.Second

type endedByHand struct {
	context.Context
	done     chan struct{}
	recorded chan struct{}
	record   sync.Once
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

func (p *endedByHand) AfterFunc(func()) func() bool {
	p.record.Do(func() { close(p.recorded) })
	return func() bool { return false }
}

func (p *endedByHand) end() { close(p.done) }

func TestARunArmsItsStopDeadlineBeforeTheFunctionScheduledAtItsCtxsEndRuns(t *testing.T) {
	t.Parallel()
	tuning := tuningFor(t)
	tuning.stopBudget = stopContextBudget
	stopClock := fakeIntakeClock()
	deadline := stopClock.Now().Add(stopContextBudget)
	readings := make(chan []time.Time, 1)
	armed := sync.OnceFunc(func() { readings <- stopClock.Armed() })
	setStopArmed(t, tuning, &armed)
	client := intakeTestClient(t)
	wanted := deliveryConsumerConfig(tuning)
	durable := newHeldDurable(tuning, client, nil, func(*intakeTuning) natsgo.ConsumerConfig { return wanted },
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
	testwait.Receive(t, "run to schedule its stop's arm at its ctx's end (clock.Outlast)", parent.recorded)
	end()
	got := testwait.Receive(t, "run's stop to arm its give-up (intakeTuning.stopArmed)", readings)
	if len(got) != 1 || !got[0].Equal(deadline) {
		t.Fatalf("as run's stop began, before the function scheduled at its ctx's end ran: the clock holds the deadlines %v, want %v alone, the budget (%s) from the clock's start",
			got, deadline, stopContextBudget)
	}
}
