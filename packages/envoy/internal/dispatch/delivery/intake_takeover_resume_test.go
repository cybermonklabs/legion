package delivery

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func resumeFirstCreate(t *testing.T, observer *envoybustest.Client, resuming func() bool) *atomic.Int32 {
	t.Helper()
	creates := &atomic.Int32{}
	tuning := tuningFor(t)
	create := tuning.createDurable
	tuning.createDurable = func(ctx context.Context, client *bus.Client, config jetstream.ConsumerConfig) (*jetstream.ConsumerInfo, error) {
		if !resuming() || creates.Add(1) > 1 {
			return create(ctx, client, config)
		}
		fail := func(format string, args ...any) (*jetstream.ConsumerInfo, error) {
			err := fmt.Errorf(format, args...)
			t.Errorf("control: the stub could not answer the take-over's first create with a resumed durable: %v", err)
			return nil, err
		}
		resumed := config
		resumed.DeliverSubject = natsgo.NewInbox()
		sub, err := observer.Connection().SubscribeSync(resumed.DeliverSubject)
		if err != nil {
			return fail("subscribe the resumed durable's deliver subject: %w", err)
		}
		defer func() { _ = sub.Unsubscribe() }()
		if _, err := create(ctx, client, resumed); err != nil {
			return fail("create the resumed durable: %w", err)
		}
		if _, err := sub.NextMsgWithContext(testwait.Context(t)); err != nil {
			return fail("wait for the resumed durable's first delivery: %w", err)
		}
		info, err := create(ctx, client, resumed)
		if err != nil {
			return fail("create the resumed durable again for its answer: %w", err)
		}
		if info.Delivered.Consumer == 0 {
			return fail("the resumed durable's answer reports nothing delivered (ack pending %d)", info.NumAckPending)
		}
		return info, nil
	}
	return creates
}

func TestATakeOverWhoseCreateResumesADeletedDurablesStateCreatesItAgain(t *testing.T) {
	t.Parallel()
	ackWaitPastTheRun(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)
	var resuming atomic.Bool
	creates := resumeFirstCreate(t, publisher, resuming.Load)

	const inFlight = 130
	var holderTried <-chan struct{}
	holder := startIntakeProcessWith(t, pool, natsURL, func(number int) bool { return number == inFlight }, func(intake *Intake) {
		intake.clock = fakeIntakeClock()
		holderTried = firstTryEnded(intake)
	})
	awaitBoundDurable(t, publisher)
	testwait.Receive(t, "the holder's first try for the hold to end", holderTried)
	resuming.Store(true)
	tries := newHoldTries()
	standby := startIntakeProcessWith(t, pool, natsURL, nil, tries.on)
	tries.standBy(t, "the standby, while the holder held the durable", 0)

	sequences := []uint64{publishMergedPullRequest(t, publisher, inFlight)}
	waitFor(t, func() bool { return holder.fetches(inFlight) == 1 }, func() string {
		return "the holder never started on the first message: " + consumerState(publisher)
	})
	sequences = append(sequences, publishMergedPullRequest(t, publisher, inFlight))
	awaitAckPending(t, publisher, len(sequences))

	stopHolderPastItsHandler(t, holder, publisher, sequences[0])

	if !tries.next(t, "the standby's first try after the holder's stop released its hold") {
		t.Fatalf("the standby's try did not leave it delivering: %s", consumerState(publisher))
	}
	waitFor(t, func() bool { return standby.fetches(inFlight) > 0 }, func() string {
		return fmt.Sprintf("the message the holder handed back, pull request %d at stream sequence %d, never reached the standby that took the durable over: creates %d; %s",
			inFlight, sequences[len(sequences)-1], creates.Load(), consumerState(publisher))
	})
	info := requireDeliveredOnceAfterTakeOver(t, publisher, sequences)
	if got, want := info.Config.OptStartSeq, sequences[1]; got != want {
		t.Fatalf("the standby took the durable over at stream sequence %d, want %d, the message the holder handed back", got, want)
	}
	if got := creates.Load(); got != 2 {
		t.Fatalf("the standby tried its create %d times, want 2: the resumed answer, and the create that made the durable again", got)
	}
}
