package delivery

// The three things the build before holds asked of its bind (#2913), asked of the hold and the
// take-over that replaced it: two processes polling one durable never both bind it, a holder that
// stops is replaced within a bound the code states, and a take-over that cannot finish gives its
// subscription up rather than leaving a binding no other process can see.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// takeOverAttempt is one intake's own process: its client, its lease pool and the intake itself,
// whose attempt the row drives by hand, as a bind poll does (heldDurable.run).
type takeOverAttempt struct {
	intake *Intake
	client *bus.Client
}

// newTakeOverProcess is one envoy-dispatch process's delivery intake over pool's database and
// natsURL's server, with a lease pool and a NATS client of its own, as a second process has. It
// starts nothing: a row that drives attempt itself, as
// TestTwoProcessesPollingOneDurableNeverBothBindIt does, orders the two attempts itself rather
// than leaving them to two tickers, and a row that wants the intake's own loop runs it
// (startIntake, runNotingAttempts).
func newTakeOverProcess(t *testing.T, pool *store.Pool, natsURL string) *takeOverAttempt {
	t.Helper()
	second := storetest.SecondProcess(t, &store.Store{Pool: pool})
	leases := deliveryTestLeases(t, second.Pool)
	client, err := bus.Connect([]string{natsURL}, bus.WithName(intakeConnectionName))
	if err != nil {
		t.Fatalf("connect the process's intake: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	intake := newIntake(tuningFor(t), client, second.Pool, leases, newFakeGitHub(t).newTestClient(), events.NewBroker(),
		loadedSettingsCache(t, t.Context(), second.Pool), unrenamed())
	t.Cleanup(func() { intake.stop(testwait.Context(t)) })
	return &takeOverAttempt{intake: intake, client: client}
}

// delivers is the deliver subject this intake delivers at, empty while it delivers nothing. Read
// after its attempt has returned, which is the only writer.
func (a *takeOverAttempt) delivers() string { return a.intake.subject }

// Two processes polling one durable never both bind it, whether one polls after the other or both
// poll at once: the durable's hold admits one of them, and the take-over that follows runs under
// the durable's consumer lease, so the second process neither subscribes nor recreates the
// durable. This is the regression lock the build before holds kept on its bind
// (TestTwoProcessesPollingOneDurableNeverBothBindIt in #2913), asked of the mechanism that
// replaced it.
func TestTwoProcessesPollingOneDurableNeverBothBindIt(t *testing.T) {
	t.Parallel()
	t.Run("back to back", func(t *testing.T) {
		pool, ctx := deliveryTestPool(t)
		seedDeliverySettings(t, ctx, pool)
		natsURL := testnats.URL(t)
		publisher := intakeTestClient(t)
		first, second := newTakeOverProcess(t, pool, natsURL), newTakeOverProcess(t, pool, natsURL)

		first.intake.attempt(ctx)
		second.intake.attempt(ctx)

		requireOneBinder(t, publisher, first, second)
	})

	t.Run("at once", func(t *testing.T) {
		pool, ctx := deliveryTestPool(t)
		seedDeliverySettings(t, ctx, pool)
		natsURL := testnats.URL(t)
		publisher := intakeTestClient(t)
		first, second := newTakeOverProcess(t, pool, natsURL), newTakeOverProcess(t, pool, natsURL)

		// Both attempts are made from a goroutine of their own, released together, so neither
		// process's take-over is ordered ahead of the other's.
		start := make(chan struct{})
		var attempting sync.WaitGroup
		for _, process := range []*takeOverAttempt{first, second} {
			attempting.Go(func() {
				<-start
				process.intake.attempt(ctx)
			})
		}
		close(start)
		testwait.Returns(t, "both processes' attempts to take the durable over to return", attempting.Wait)

		requireOneBinder(t, publisher, first, second)
	})
}

// requireOneBinder holds that exactly one of the two processes delivers from the durable, and
// that the server reports the durable bound to that one's deliver subject.
func requireOneBinder(t *testing.T, publisher *bus.Client, first, second *takeOverAttempt) {
	t.Helper()
	bound := []string{}
	for _, subject := range []string{first.delivers(), second.delivers()} {
		if subject != "" {
			bound = append(bound, subject)
		}
	}
	if len(bound) != 1 {
		t.Fatalf("%d of the two processes deliver from the durable (%v), want exactly one: %s",
			len(bound), bound, consumerState(publisher))
	}
	info := awaitPushBound(t, publisher, "", "the durable the two processes polled is bound to neither of them")
	if info.Config.DeliverSubject != bound[0] {
		t.Fatalf("the durable delivers to %s, want the one binder's subject %s", info.Config.DeliverSubject, bound[0])
	}
}

// A check can begin its lookup after the hold's loss deadline, before the run loop selects Lost.
// It must return without waiting for NATS to reconnect or for another move of the hold's clock.
func TestADurableLookupAfterHoldLossEndsBeforeTheConnectionReturns(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	// newTakeOverProcess's client creates no stream: own it as the manual take-over fixture does.
	intakeTestClient(t)
	proxy := testnats.StartProxy(t, testnats.URL(t))
	process := newTakeOverProcess(t, pool, proxy.URL())
	intake := process.intake
	holdClock := fakeIntakeClock()
	intake.holdClock = holdClock
	leases := &cuttableLeases{pool: intake.leases}
	intake.leases = leases
	t.Cleanup(func() {
		proxy.Restore()
		leases.cut.Store(false)
	})

	// Drive the attempt and lookup ourselves, as the manual take-over fixture does, so the run
	// loop cannot select Lost and clear the hold before this late lookup begins.
	intake.attempt(ctx)
	if intake.hold == nil || process.delivers() == "" {
		t.Fatal("control: the process never took the durable under its hold")
	}
	info, err := intake.lookupDurable(ctx)
	if err != nil {
		t.Fatalf("control: read the durable while the hold and connection are live: %v", err)
	}
	if info.Config.DeliverSubject != process.delivers() {
		t.Fatalf("control: the durable delivers to %s, want this process's subject %s",
			info.Config.DeliverSubject, process.delivers())
	}

	leases.cut.Store(true)
	proxy.Cut()
	waitFor(t, func() bool { return !process.client.Connected() }, func() string {
		return "the holder's client still reads connected after its link was cut"
	})
	deadline := loseHold(t, holdClock, intake)
	// The caller must outlive Receive's GiveUpAt alarm.
	lookup, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	returned := make(chan error, 1)
	go func() {
		_, err := intake.lookupDurable(lookup)
		returned <- err
	}()
	err = testwait.Receive(t, "the late durable lookup to return at the lost hold, with NATS still cut and the hold clock unmoved", returned)
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, bus.ErrReconnecting) {
		t.Fatalf("the late durable lookup answered %v, want the hold's deadline ending its wait for the connection", err)
	}
	if err := lookup.Err(); err != nil {
		t.Fatalf("control: the caller ended before the late lookup returned: %v", err)
	}
	if process.client.Connected() {
		t.Fatal("control: the connection returned before the late lookup did")
	}
	if now := holdClock.Now(); !now.Equal(deadline) {
		t.Fatalf("control: the hold clock moved to %s, want the loss deadline %s", now, deadline)
	}
}

// A read begun while disconnected must release the consumer lease without waiting for admission.
// The hold and caller stay live, and the same intake can take the durable on its next attempt.
func TestATakeOverReadMadeWhileDisconnectedReleasesItsConsumerLease(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	// newTakeOverProcess's client creates no stream: own it as the manual take-over fixture does.
	intakeTestClient(t)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t),
		"$JS.API.CONSUMER.INFO."+bus.Stream+"."+bus.DispatchDeliveryDurable)
	proxy := testnats.StartProxy(t, relay.URL())
	process := newTakeOverProcess(t, pool, proxy.URL())
	intake := process.intake
	intake.takeHold(ctx)
	if intake.hold == nil {
		t.Fatal("control: the intake never took the durable's hold")
	}
	relay.Arm(0)
	proxy.Cut()
	waitFor(t, func() bool { return !process.client.Connected() }, func() string {
		return "the take-over's client still reads connected after its link was cut"
	})
	call, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	type answer struct {
		ran bool
		err error
	}
	returned := make(chan answer, 1)
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		proxy.Restore()
		testwait.Receive(t, "the disconnected take-over read's goroutine to finish", done)
	})
	go func() {
		defer close(done)
		var readErr error
		ran := duty.Exclusive(call, intake.tuning.log, intake.leases, consumerLease(intake.name), time.Time{}, 0,
			func(leased context.Context) { _, readErr = intake.readDurable(leased) })
		returned <- answer{ran: ran, err: readErr}
	}()
	got := testwait.Receive(t, "the disconnected take-over read to release its consumer lease before reconnect", returned)
	if !got.ran || !errors.Is(got.err, bus.ErrReconnecting) || errors.Is(got.err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("the disconnected take-over read ran=%t error=%v, want the lease taken and a native reconnect refusal", got.ran, got.err)
	}
	if call.Err() != nil || process.client.Connected() || !intake.holds() {
		t.Fatalf("control: the caller ended (%v), connection returned (%t), or hold was lost (%t)",
			call.Err(), process.client.Connected(), !intake.holds())
	}
	if subject := process.delivers(); subject != "" {
		t.Fatalf("the disconnected take-over read bound deliver subject %s, want none", subject)
	}
	if held, err := duty.LeaseHeld(ctx, pool, consumerLease(intake.name)); err != nil || held {
		t.Fatalf("the disconnected take-over read left its consumer lease held=%t error=%v", held, err)
	}
	if sent := relay.Sent(); sent != 0 {
		t.Fatalf("the disconnected take-over read sent %d consumer requests, want none", sent)
	}
	proxy.Restore()
	waitFor(t, process.client.Connected, func() string { return "the take-over's connection did not return" })
	intake.attempt(ctx)
	if process.delivers() == "" {
		t.Fatal("the next attempt did not bind the durable after the connection returned")
	}
}

// A read lost under the consumer lease ends that attempt instead of retrying under the lease.
// The next attempt, outside the old lease, can read again and bind the durable.
func TestATakeOverReadLostInFlightReleasesItsConsumerLeaseBeforeTheNextAttempt(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	// newTakeOverProcess's client creates no stream: own it as the manual take-over fixture does.
	intakeTestClient(t)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t),
		"$JS.API.CONSUMER.INFO."+bus.Stream+"."+bus.DispatchDeliveryDurable)
	process := newTakeOverProcess(t, pool, relay.URL())
	intake := process.intake
	// The first read is attempt's lookup outside the lease; the second is takeOver's under it.
	relay.PassThenDrop(1, 1)
	call, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	returned := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the interrupted take-over attempt's goroutine to finish", returned)
	})
	go func() {
		defer close(returned)
		intake.attempt(call)
	}()
	waitFor(t, func() bool { return relay.Sent() >= 2 }, func() string {
		return "the take-over never sent its consumer read under the lease"
	})
	if held, err := duty.LeaseHeld(ctx, pool, consumerLease(intake.name)); err != nil || !held {
		t.Fatalf("control: the interrupted consumer read holds no lease: held=%t error=%v", held, err)
	}
	conn := process.client.Connection()
	before := conn.Stats().Reconnects
	relay.Drop()
	waitFor(t, func() bool { return conn.Stats().Reconnects > before }, func() string {
		return "the interrupted take-over's connection did not reconnect through the relay"
	})
	testwait.Receive(t, "the interrupted take-over attempt to release its consumer lease without retrying", returned)
	if call.Err() != nil {
		t.Fatalf("control: the caller ended before the interrupted take-over returned: %v", call.Err())
	}
	if subject := process.delivers(); subject != "" {
		t.Fatalf("the interrupted take-over retried under its consumer lease and bound %s, want no binding until the next attempt", subject)
	}
	if !loggedMessage(logs(), "dispatch delivery: look up NATS consumer") {
		t.Fatal("the interrupted take-over did not log the consumer read it gave up")
	}
	if held, err := duty.LeaseHeld(ctx, pool, consumerLease(intake.name)); err != nil || held {
		t.Fatalf("the interrupted take-over left its consumer lease held=%t error=%v", held, err)
	}
	intake.attempt(ctx)
	if process.delivers() == "" {
		t.Fatal("the next attempt did not bind the durable after the interrupted read")
	}
}

// A holder that stops is replaced inside the bound the code states, which is the half of the
// durable's single binding that makes it worth having. This is #2913's regression lock on the
// hand-over, measured against the mechanism that replaced its bind: the exclusion the hold buys
// must not be paid for with a slower hand-over.
//
// The bound the code states is one poll: a standby tries for the hold every durableBindInterval,
// so it takes the durable over within one interval of the holder releasing its hold
// (durableBindInterval). The holder releases its hold as it stops; one that kept it would leave the
// standby the hold's lapse (intakeHoldTTL) to wait out. The standby here tries on a fake hold clock
// the row moves one durableBindInterval at a time (holdTries), and the row requires that its first
// try after the holder's stop takes the durable over: once the stop has returned and the server
// reports the holder's subscription gone, one move of one interval, and no second. Before the stop
// it has tried twice, at its start and at one ordinary poll, finding the hold held each time, so the
// hand-over is one of its ordinary polls and not its first. The hand-over after a holder *dies* is
// the slower one, bounded by the hold's lapse
// (TestAnAbandonedHoldersMessagesReachTheStandbyWithinTheHoldsLapse).
func TestAHolderThatStopsIsReplacedWithinTheBoundTheCodeStates(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)

	var holderTried <-chan struct{}
	holder := startIntakeProcessWith(t, pool, natsURL, nil, func(intake *Intake) { holderTried = firstTryEnded(intake) })
	held := awaitPushBound(t, publisher, "", "the holder never bound the durable")
	testwait.Receive(t, "the holder's first try for the hold to end", holderTried)
	tries := newHoldTries()
	loggedBeforeStandby := len(logs())
	standby := startIntakeProcessWith(t, pool, natsURL, nil, tries.on)
	tries.standBy(t, "the standby, while the holder held the durable", 1)
	// The standby stood by because it read the hold live elsewhere, which takeHold logs, and not for
	// another reason (a failed read of the hold): the line is the standby's, logged after it started.
	if !loggedMessage(logs()[loggedBeforeStandby:], heldElsewhere) {
		t.Fatalf("the standby never stood by for the durable the holder holds (%q); the messages it logged were %q",
			heldElsewhere, loggedMessages(logs()[loggedBeforeStandby:]))
	}

	holder.stop()
	stopped := testwait.Now()
	// The stop's drain took the holder's subscription off the durable; the server reports it once it
	// has handled the unsubscribe, which a take-over reads (boundElsewhere).
	waitFor(t, func() bool { return !deliveryDurableBound(publisher) }, func() string {
		return "the stopped holder's subscription is still on the durable: " + consumerState(publisher)
	})
	if !tries.next(t, "the standby's first poll after the holder stopped") {
		t.Fatalf("the standby's first poll after the holder stopped, one durableBindInterval (%s) on its clock, did not take the durable over: %s",
			durableBindInterval, consumerState(publisher))
	}
	// The wait above read the holder's binding gone, so any binding now is the standby's, on
	// whichever subject its take-over chose, which the check below reads.
	taken := awaitPushBound(t, publisher, "", "the standby that took the durable over is not bound to it")
	t.Logf("the standby took the durable over %s after the holder stopped", testwait.Now().Sub(stopped))

	publishMergedPullRequest(t, publisher, 11)
	waitFor(t, func() bool { return standby.fetches(11) == 1 }, func() string {
		return "the standby that took the durable over did not handle a message: " + consumerState(publisher)
	})
	if taken.Config.DeliverSubject == held.Config.DeliverSubject {
		t.Fatalf("the standby took the durable over on the holder's own deliver subject %s", taken.Config.DeliverSubject)
	}
}

// A take-over that cannot finish gives its subscription up rather than leaving a binding no other
// process can see: the subscribe runs before the create (so the durable is bound from the moment
// it exists, TestATakeOverCreatesTheDurableAlreadyBound), and a create that never lands therefore
// leaves a subscription on a durable that does not exist. The intake drops it whole, says so at
// ERROR, and binds the durable afresh on a later attempt. This is what #2913's
// TestABindTheServerNeverConfirmsIsUnsubscribedAndFails held of its confirmation step, asked of
// the step that replaced it: there is no confirmation read any more, because the create's own
// answer is the confirmation.
//
// The take-over's bound and its waits between tries run on the intake's hold clock
// (heldDurable.holdClock, finishTakeOver, retryHeld), a fake the row moves: to the take-over's finish
// deadline, takeOverFinishWithin past its start, where it gives the create up, and, once the creates
// land, a takeOverFirstRetry at a time to the retry of a take-over that began again meanwhile.
func TestATakeOverWhoseCreateNeverLandsGivesItsSubscriptionUp(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)

	var failing atomic.Bool
	failing.Store(true)
	attempts := failCreatesWhile(t, failing.Load)
	holdClock := fakeIntakeClock()
	start := holdClock.Now()
	process := startIntakeProcessWith(t, pool, natsURL, nil, func(intake *Intake) { intake.holdClock = holdClock })

	// The take-over subscribes before its create, so a subscription stands while the creates
	// fail. That subscription is read here, and the row then holds that this very one is given
	// up whole: its keyed runner is stopped (heldDurable.stopDeliveringWithin), which no later
	// attempt undoes, since each one subscribes afresh.
	var subscribed *intakeDelivery
	waitFor(t, func() bool {
		process.intake.mu.Lock()
		subscribed = process.intake.delivering
		process.intake.mu.Unlock()
		return attempts.Load() > 0 && subscribed != nil
	}, func() string {
		return fmt.Sprintf("the take-over never subscribed before its create: creates=%d; %s", attempts.Load(), consumerState(publisher))
	})
	holdClock.Set(start.Add(takeOverFinishWithin))
	waitFor(t, func() bool {
		subscribed.keys.mu.Lock()
		defer subscribed.keys.mu.Unlock()
		return subscribed.keys.stopped
	}, func() string {
		return fmt.Sprintf("the take-over whose create never landed kept its subscription: creates=%d; %s; logs %v",
			attempts.Load(), consumerState(publisher), logs())
	})
	if _, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable); err == nil {
		t.Fatalf("the durable exists, so the create the test failed did land: %s", consumerState(publisher))
	}
	if !createGivenUp(logs) {
		t.Fatalf("the intake said nothing about the create it gave up on: %v", logs())
	}

	// The create lands on a later attempt, and the intake binds the durable afresh and delivers. No
	// durable existed before that create, so it is the durable's first bind, which starts at the
	// stream's next message: the pull request goes out once the durable is bound. The loop's next
	// try may have begun a take-over already, whose create failed while the row read the first, and
	// which waits takeOverFirstRetry on the hold clock before it tries the create again.
	failing.Store(false)
	moveTicks(t, holdClock, takeOverFirstRetry, func() bool { return deliveryDurableBound(publisher) }, func() string {
		return fmt.Sprintf("the intake never bound the durable afresh after the take-over it gave up; its hold clock stands %s past its start, with %v armed: %s",
			holdClock.Now().Sub(start), holdClock.Armed(), consumerState(publisher))
	})
	awaitPushBound(t, publisher, "", "the intake never bound the durable afresh after the take-over it gave up")
	publishMergedPullRequest(t, publisher, 12)
	waitFor(t, func() bool { return process.fetches(12) == 1 }, func() string {
		return "the intake never bound the durable afresh after the take-over it gave up: " + consumerState(publisher)
	})
}
