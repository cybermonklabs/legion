package delivery

import (
	"fmt"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// resumeFirstCreate makes the take-over's create (intakeTuning.createDurable) of the intakes t
// builds after it, which share it through tuningFor, answer its first call once resuming reports
// true with a durable resumed in the server's own terms, like the one a create makes when
// nats-server v2.15.1 lets it in while a delete of the same name still runs
// (heldDurable.finishTakeOver): a real durable, made with the take-over's config on a deliver
// subject of the stub's own rather than the one the intake subscribed to. nats-server delivers a
// push durable's messages only while its deliver subject has interest (consumer.go:1866, :5464), so
// the stub subscribes observer's connection there until the server has delivered the take-over's
// first message, which nothing acknowledges: the durable holds it ack pending until its ack wait,
// past the run (ackWaitPastTheRun), and never delivers it to the intake inside the run, as a
// resumed durable holds the message the deleted one had pending. The stub answers what the real
// create answers for that durable as it then stands, which reports the delivery
// (Delivered.Consumer), and fails t when it cannot. Every other call is the real create,
// unchanged. It counts the calls made once resuming reports true.
func resumeFirstCreate(t *testing.T, observer *bus.Client, resuming func() bool) *atomic.Int32 {
	t.Helper()
	creates := &atomic.Int32{}
	tuning := tuningFor(t)
	create := tuning.createDurable
	tuning.createDurable = func(js natsgo.JetStreamContext, config *natsgo.ConsumerConfig, opts ...natsgo.JSOpt) (*natsgo.ConsumerInfo, error) {
		if !resuming() || creates.Add(1) > 1 {
			return create(js, config, opts...)
		}
		// The stub runs on the intake's run loop, not the test's goroutine, so it fails t with Errorf
		// and answers its failure to the take-over as a failed create.
		fail := func(format string, args ...any) (*natsgo.ConsumerInfo, error) {
			err := fmt.Errorf(format, args...)
			t.Errorf("control: the stub could not answer the take-over's first create with a resumed durable: %v", err)
			return nil, err
		}
		resumed := *config
		resumed.DeliverSubject = natsgo.NewInbox()
		sub, err := observer.Connection().SubscribeSync(resumed.DeliverSubject)
		if err != nil {
			return fail("subscribe the resumed durable's deliver subject: %w", err)
		}
		defer func() { _ = sub.Unsubscribe() }()
		if _, err := create(js, &resumed, opts...); err != nil {
			return fail("create the resumed durable: %w", err)
		}
		if _, err := sub.NextMsgWithContext(testwait.Context(t)); err != nil {
			return fail("wait for the resumed durable's first delivery: %w", err)
		}
		info, err := create(js, &resumed, opts...)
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

// A take-over whose create answers a durable that resumed a deleted one's state makes the durable
// again, so the message the stopped holder handed back reaches the standby that took the durable
// over, rather than staying ack pending on a durable that delivers it to nobody until its ack wait.
//
// nats-server v2.15.1 lets a create of a durable land while a delete of the same name still runs,
// and the durable it makes resumes the deleted one's state (heldDurable.finishTakeOver cites the
// lines): it ignores the create's start and holds the deleted one's pending message until its ack
// wait. The row makes the standby's first create answer such a durable in the server's own terms,
// with no hooked server (resumeFirstCreate): the stub's durable has delivered the handed-back
// message to a subscription of the row's own, which never acknowledges it, and holds it ack
// pending, its ack wait past the run (ackWaitPastTheRun). The take-over reads the answer's
// delivery, deletes that durable, and its next try creates it again, which delivers the message to
// the standby.
//
// The holder is the graceful stop's (TestAGracefulStopHandsTheBufferedMessagesToTheStandby): its
// handler holds the first message of one pull request, acknowledged once the row releases it, and
// its stop hands back the second, queued behind it on its key. The standby tries for the hold on a
// fake hold clock the row moves (holdTries): one durableBindInterval to the try that takes the
// durable over, then each takeOverFirstRetry the create step's retry waits once it is armed
// (retryHeld, moveTicks), until the standby has handled the message. The row requires that message
// handled and acknowledged, once (requireDeliveredOnceAfterTakeOver), and the standby's create
// tried twice: the resumed answer, then the real create, the control that the first answer was the
// resumed one. Taking the check out of finishTakeOver keeps the resumed durable, and the message
// never reaches the standby.
func TestATakeOverWhoseCreateResumesADeletedDurablesStateCreatesItAgain(t *testing.T) {
	t.Parallel()
	// The hand-back and the take-over's create at the ack floor are what must bring the message to
	// the standby, and the resumed durable holds the message it was delivered until its ack wait, so
	// the server's own redelivery at the ack wait never comes inside the run (ackWaitPastTheRun).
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
	// The holder created the durable at that try and tries for nothing more while it delivers, so
	// every create from here on is the standby's.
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

	holderStopped := make(chan struct{})
	go func() {
		defer close(holderStopped)
		holder.stop()
	}()
	// The stop hands the queued message back as it stops the keyed runner, and only then waits for
	// the handler holding the first; released before that, the handler would return while the
	// runner still ran and be handed the queued one.
	waitFor(t, holder.keyedRunnerStopped, func() string {
		return "the stopping holder has not stopped its keyed runner: " + consumerState(publisher)
	})
	holder.release()
	testwait.Receive(t, "the holder's stop to return once its handler finished", holderStopped)
	waitFor(t, func() bool { return !deliveryDurableBound(publisher) }, func() string {
		return "the stopped holder's subscription is still on the durable: " + consumerState(publisher)
	})
	awaitAckFloor(t, publisher, sequences[0], "the stopped holder's acknowledgement of the first message")

	// The move fires the standby's armed try, which takes the hold and the durable over; its first
	// create answers the resumed durable, and the step waits takeOverFirstRetry on the hold clock
	// before it creates the durable again, which moveTicks passes once that wait is armed.
	tries.clock.Advance(durableBindInterval)
	moveTicks(t, tries.clock, takeOverFirstRetry, func() bool { return standby.fetches(inFlight) > 0 }, func() string {
		return fmt.Sprintf("the message the holder handed back, pull request %d at stream sequence %d, never reached the standby that took the durable over: creates %d; the standby's hold clock stands at %s, with %v armed; %s",
			inFlight, sequences[len(sequences)-1], creates.Load(), tries.clock.Now(), tries.clock.Armed(), consumerState(publisher))
	})
	if !tries.ended(t, "the standby's try that took the durable over to end") {
		t.Fatalf("the standby handled the message, but its try did not leave it delivering: %s", consumerState(publisher))
	}
	if got, want := deliveryConsumerInfo(t, publisher).Config.OptStartSeq, sequences[1]; got != want {
		t.Fatalf("the standby took the durable over at stream sequence %d, want %d, the message the holder handed back", got, want)
	}
	requireDeliveredOnceAfterTakeOver(t, publisher, sequences)
	if got := creates.Load(); got != 2 {
		t.Fatalf("the standby tried its create %d times, want 2: the resumed answer, and the create that made the durable again", got)
	}
}
