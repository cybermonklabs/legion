package delivery

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func lossWatchers(durable *heldDurable) int {
	return int(durable.lossWatchers.Load())
}

// If this test fails because it is brittle, delete it.
func TestTakingTheDurableAgainUnderOneHoldLeavesNoLossWatcherPerAttempt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		refuse bool
	}{
		{name: "every create refused by the grant", refuse: true},
		{name: "a create that succeeds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			var creates atomic.Int32
			tuning := tuningFor(t)
			create := tuning.createDurable
			tuning.createDurable = func(js natsgo.JetStreamContext, config *natsgo.ConsumerConfig, opts ...natsgo.JSOpt) (*natsgo.ConsumerInfo, error) {
				creates.Add(1)
				if tc.refuse {
					return nil, fmt.Errorf("the test's grant refuses the create: %w", bus.ErrPublishDenied)
				}
				return create(js, config, opts...)
			}
			publisher := intakeTestClient(t)
			tries := newHoldTries()
			holder := startIntakeProcessWithDayLongRows(t, pool, testnats.URL(t), nil, tries.on)
			watchers := func() int { return lossWatchers(&holder.intake.heldDurable) }
			delivers := tries.first(t, "the holder's try for the durable as it starts")
			if !tc.refuse {
				if !delivers {
					t.Fatal("control: the holder's first try did not leave it delivering")
				}
				awaitBoundDurable(t, publisher)
				waitFor(t, func() bool { return watchers() == 1 }, func() string {
					return fmt.Sprintf("control: %d loss watchers run for the one bound delivery, want 1", watchers())
				})
				return
			}
			if delivers {
				t.Fatal("control: the holder delivers from the durable although the grant refused its create")
			}
			if creates.Load() < 1 {
				t.Fatal("control: the holder's try at its start did not try to create the durable")
			}
			hold := subscribedDelivery(holder.intake).hold
			const attempts = 6
			testwait.Until(t, fmt.Sprintf("the holder to try %d creates, one try at a time", attempts), func() (string, bool) {
				if creates.Load() >= attempts {
					return "", true
				}
				if tries.next(t, "the holder's next try for the durable") {
					t.Fatal("control: the holder delivers from the durable although the grant refused its create")
				}
				return fmt.Sprintf("the holder tried %d creates, want %d", creates.Load(), attempts), false
			})
			if subscribedDelivery(holder.intake).hold != hold || !holdLive(t, pool, holder.intake.holder) {
				t.Fatal("control: the holder's take-overs did not all run under the one hold it took first, still live")
			}
			waitFor(t, func() bool { return watchers() <= 1 }, func() string {
				return fmt.Sprintf("%d loss watchers are still running after %d take-overs under one live hold, want at most 1: each subscribe left one waiting for the hold's end",
					watchers(), creates.Load())
			})
		})
	}
}

type unconfirmedHandBack struct {
	holderAndStandby
	pool      *store.Pool
	relay     *testnats.StallRelay
	recorded  *durableEvents
	from      int
	publisher *bus.Client
	sequences []uint64
	stopped   <-chan struct{}
	logs      func() []map[string]any
}

func stopWithAnUnconfirmedHandBack(t *testing.T, options ...bus.ConnectOption) unconfirmedHandBack {
	t.Helper()
	var row unconfirmedHandBack
	row.logs = captureIntakeLogs(t)
	ackWaitPastTheRun(t)
	tuning := tuningFor(t)
	pool, ctx := deliveryTestPool(t)
	row.pool = pool
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	row.relay = testnats.StartStallRelay(t, natsURL)
	row.publisher = intakeTestClient(t)
	row.recorded = watchDurableEvents(t, natsURL)

	const inFlight = 100
	row.holderAndStandby = startHolderAndStandby(t, pool, row.publisher, row.relay.URL(), natsURL, inFlight, options...)
	holder := row.holder
	holderConn := holder.client.Connection()
	row.sequences = append(row.sequences, publishMergedPullRequest(t, row.publisher, inFlight))
	waitFor(t, func() bool { return holder.fetches(inFlight) == 1 }, func() string {
		return "the holder never started on the first message: " + consumerState(row.publisher)
	})
	row.sequences = append(row.sequences, publishMergedPullRequest(t, row.publisher, inFlight))
	waitFor(t, func() bool { return queuedBehindKeys(subscribedDelivery(holder.intake)) == 1 }, func() string {
		return fmt.Sprintf("control: %d message(s) wait behind the holder's handler, want the second message: %s", queuedBehindKeys(subscribedDelivery(holder.intake)), consumerState(row.publisher))
	})

	wait := tuning.callWait.Swap(math.MaxInt64)
	restoreWait := sync.OnceFunc(func() { tuning.callWait.Store(wait) })
	t.Cleanup(restoreWait)
	var stalling sync.Once
	filled := make(chan error, 1)
	letGo := make(chan struct{})
	release := sync.OnceFunc(func() { close(letGo) })
	t.Cleanup(release)
	hook := func() {
		stalling.Do(func() {
			restoreWait()
			row.relay.Stall()
			filled <- writeFiller(holderConn)
			<-letGo
		})
	}
	delivery := subscribedDelivery(holder.intake)
	delivery.beforeHandBackPublish.Store(&hook)
	row.from = row.recorded.count()
	stopped := make(chan struct{})
	row.stopped = stopped
	go func() {
		holder.stop()
		close(stopped)
	}()
	waitFor(t, holder.keyedRunnerStopped, func() string {
		return "the stopping holder has not stopped its keyed runner: " + consumerState(row.publisher)
	})
	holder.release()
	if err := testwait.Receive(t, "the stop's hand-back to reach its publish and the filler to be written (control)", filled); err != nil {
		t.Fatalf("control: the holder's connection did not write the filler into its socket: %v", err)
	}
	row.relay.AwaitParked(t)
	release()
	waitFor(t, delivery.handedBack, func() string {
		return "control: the stop's hand-back was never published once the hook let it go: " + consumerState(row.publisher)
	})
	testwait.Receive(t, "the hand-back's publish to return on the stalled link (control)", delivery.handBacksLanded())
	return row
}

func (row unconfirmedHandBack) passStop(t *testing.T) {
	t.Helper()
	passStopOn(t, row.stopClock, row.holdClock, row.callClock, row.stopped)
}

func (row unconfirmedHandBack) finalize(t *testing.T, done func() bool, what func() string) {
	t.Helper()
	moveTicks(t, row.holdClock, intakeFlushWait, done, what)
}

func closedChannel(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func holdReleased(t *testing.T, pool *store.Pool) bool {
	t.Helper()
	var gone bool
	if err := pool.QueryRow(t.Context(), "select not exists (select 1 from duty_holds where name = $1)",
		intakeHoldName(bus.DispatchDeliveryDurable)).Scan(&gone); err != nil {
		t.Fatalf("read the delivery durable's hold: %v", err)
	}
	return gone
}

func writeFiller(conn *natsgo.Conn) error {
	if err := conn.Publish("testdelivery.stall.filler", make([]byte, 64<<10)); err != nil {
		return err
	}
	return writtenIntoTheSocket(conn)
}

func writtenIntoTheSocket(conn *natsgo.Conn) error {
	var readErr error
	waited := testwait.InHelper("writtenIntoTheSocket", "nats.go to write what it had buffered into its socket", func() bool {
		buffered, err := conn.Buffered()
		if err != nil {
			readErr = err
			return true
		}
		return buffered == 0
	})
	if readErr != nil {
		return readErr
	}
	return waited
}

func requireHandBackStillOnTheHolder(t *testing.T, relay *testnats.StallRelay) {
	t.Helper()
	if bytes.Contains(relay.ReadByRelay(t), []byte("-NAK")) {
		t.Fatal("control: the hand-back's -NAK reached the relay before its window filled, so it left the holder's socket")
	}
}

func moveAndRequireNoLateHandBack(t *testing.T, row unconfirmedHandBack) {
	t.Helper()
	row.standby.untilDelivering(t, "the standby to take over the released hold")
	row.recorded.waitFor(t, func() bool { return slices.Contains(row.recorded.since(row.from), durableCreated) }, func() string {
		return fmt.Sprintf("the standby did not take over the released hold and create the durable: %q; %s", row.recorded.since(row.from), consumerState(row.publisher))
	})
	row.relay.Move()
	row.relay.AwaitEnded(t)
	row.recorded.barrier(t)
	t.Logf("events after the stop: %q", row.recorded.since(row.from))
	requireNoHandBackAfterCreation(t, row.recorded, row.from, row.publisher, row.sequences)
}

func TestAHandBackUnconfirmedInTheSocketAtShutdownNeverReachesTheStandbysDurable(t *testing.T) {
	t.Parallel()
	row := stopWithAnUnconfirmedHandBack(t)
	row.passStop(t)
	if !loggedMessage(row.logs(), intakeHoldFinalizing) || !holdLive(t, row.pool, row.holder.intake.holder) {
		t.Fatalf("control: the stop released its hold although no flush could confirm its hand-back; logged %q", loggedMessages(row.logs()))
	}
	requireHandBackStillOnTheHolder(t, row.relay)
	var runs sync.WaitGroup
	closed := make(chan struct{})
	go func() {
		stopIntakes(&runs, &row.holder.intake.heldDurable)
		close(closed)
	}()
	row.finalize(t, func() bool { return closedChannel(closed) }, func() string {
		return fmt.Sprintf("StartIntakes' stop has not returned: the finalizer did not release the hold once the client closed; logged %q", loggedMessages(row.logs()))
	})
	if !holdReleased(t, row.pool) {
		t.Fatal("control: StartIntakes' stop returned with the hold not released")
	}
	moveAndRequireNoLateHandBack(t, row)
}

func TestAHandBackOnAConnectionGivenUpAsStaleNeverReachesTheStandbysDurable(t *testing.T) {
	t.Parallel()
	row := stopWithAnUnconfirmedHandBack(t, bus.WithSilentCutDetection())
	row.passStop(t)
	requireHandBackStillOnTheHolder(t, row.relay)
	row.finalize(t, func() bool { return row.relay.Accepted() >= 2 && holdReleased(t, row.pool) }, func() string {
		return fmt.Sprintf("control: the holder has not reconnected on a new socket and released its hold: %d connection(s) through the relay, hold released=%t; logged %q",
			row.relay.Accepted(), holdReleased(t, row.pool), loggedMessages(row.logs()))
	})
	moveAndRequireNoLateHandBack(t, row)
}

func TestAHandBackAnEarlierDeliveryLeftUnconfirmedKeepsTheHoldAtTheStop(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	relay := testnats.StartStallRelay(t, natsURL)
	publisher := intakeTestClient(t)
	recorded := watchDurableEvents(t, natsURL)
	client, err := bus.Connect([]string{relay.URL()}, bus.WithName(intakeConnectionName))
	if err != nil {
		t.Fatalf("connect the holder through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	handed := make(chan *natsgo.Msg, 1)
	durable := newHeldDurable(tuningFor(t), client, dayLongHoldRows{deliveryTestLeases(t, pool)}, deliveryConsumerConfig, intakeKeyWithoutWindow,
		func(_ *intakeDelivery, message intakeMessage) {
			select {
			case handed <- message.msg:
			default:
			}
		})
	holdClock := fakeIntakeClock()
	durable.holdClock = holdClock
	if durable.takeHold(ctx); !durable.holds() {
		t.Fatal("control: the holder did not take the delivery durable's hold")
	}
	first := durable.config(durable.tuning)
	if _, err := durable.subscribe(first.DeliverSubject); err != nil {
		t.Fatalf("subscribe the holder's first delivery at %s: %v", first.DeliverSubject, err)
	}
	if _, err := publisher.JS().AddConsumer(bus.Stream, &first); err != nil {
		t.Fatalf("create the delivery durable: %v", err)
	}
	token := intakeHoldToken{subject: first.DeliverSubject}
	if err := durable.hold.SetToken(ctx, token.String()); err != nil {
		t.Fatalf("record the holder's deliver subject: %v", err)
	}
	durable.recorded, durable.subject = token, first.DeliverSubject
	earlier := delivering(&durable)
	t.Cleanup(func() {
		finalized := make(chan struct{})
		go func() {
			defer close(finalized)
			durable.waitFinalizers()
		}()
		moveTicks(t, holdClock, intakeFlushWait, func() bool { return closedChannel(finalized) }, func() string {
			return fmt.Sprintf("the holder's hand-back finalizer did not return once the link moved; logged %q", loggedMessages(logs()))
		})
	})
	t.Cleanup(func() {
		relay.Move()
		durable.stop(cancelled())
	})

	standby := newHoldTries()
	startIntakeProcessWith(t, pool, natsURL, nil, standby.on)
	standby.standBy(t, "the standby, while the holder held the durable", 0)
	from := recorded.count()
	sequences := []uint64{publishMergedPullRequest(t, publisher, 100)}
	msg := testwait.Receive(t, "the holder's first delivery to be handed the message (control)", handed)

	relay.Freeze()
	holderConn := client.Connection()
	if err := writeFiller(holderConn); err != nil {
		t.Fatalf("control: the holder's connection did not write the filler into its socket: %v", err)
	}
	relay.AwaitParked(t)
	earlier.handBack(msg)
	testwait.Receive(t, "the first delivery's hand-back to return on the frozen link (control)", earlier.handBacksLanded())
	if !earlier.handedBack() {
		t.Fatalf("control: the first delivery withheld its hand-back; logged %q", loggedMessages(logs()))
	}
	if err := writtenIntoTheSocket(holderConn); err != nil {
		t.Fatalf("control: nats.go did not write the hand-back into the socket: %v", err)
	}
	requireHandBackStillOnTheHolder(t, relay)

	durable.StopDelivering(cancelled())
	second := durable.config(durable.tuning)
	if _, err := durable.subscribe(second.DeliverSubject); err != nil {
		t.Fatalf("subscribe the holder's second delivery at %s: %v", second.DeliverSubject, err)
	}
	if latest := delivering(&durable); latest == earlier || latest.hold != earlier.hold || latest.handedBack() {
		t.Fatal("control: the holder's second delivery is not a new one under the same hold that handed nothing back")
	}
	stopped := make(chan struct{})
	go func() {
		durable.stop(cancelled())
		close(stopped)
	}()
	moveTicks(t, holdClock, intakeFlushWait, func() bool { return closedChannel(stopped) }, func() string {
		return fmt.Sprintf("the holder's stop did not return once its flush's bound passed; its hold clock stands at %s, with %v armed", holdClock.Now(), holdClock.Armed())
	})
	if !holdLive(t, pool, durable.holder) {
		t.Fatalf("the stop released its hold while the earlier delivery's hand-back was unconfirmed in the socket's send queue, so a standby can recreate the durable before the link moves and sends it; events %q", recorded.since(from))
	}
	relay.Move()
	moveTicks(t, holdClock, intakeFlushWait, func() bool { return !holdLive(t, pool, durable.holder) }, func() string {
		return fmt.Sprintf("the holder kept its hold once the link moved: its finalizer never confirmed the hand-back; logged %q", loggedMessages(logs()))
	})
	standby.untilDelivering(t, "the standby to take over the released hold")
	requireHandBackBeforeCreation(t, recorded, from, publisher, sequences)
}

func delivering(durable *heldDurable) *intakeDelivery {
	durable.mu.Lock()
	defer durable.mu.Unlock()
	return durable.delivering
}

func TestAnEarlierDeliverysHandBackAdmittedBeforeItsPublishKeepsTheHoldAtTheStop(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	client := intakeTestClient(t)
	recorded := watchDurableEvents(t, natsURL)

	const number = 100
	keying := make(chan struct{})
	var entered sync.Once
	letKeyingGo := make(chan struct{})
	releaseKeying := sync.OnceFunc(func() { close(letKeyingGo) })
	t.Cleanup(releaseKeying)
	tuning := tuningFor(t)
	durable := newHeldDurable(tuning, client, dayLongHoldRows{deliveryTestLeases(t, pool)}, deliveryConsumerConfig,
		func(msg *natsgo.Msg) (string, *contracts.Envelope, bool) {
			entered.Do(func() { close(keying) })
			<-letKeyingGo
			return intakeKeyWithoutWindow(msg)
		}, func(*intakeDelivery, intakeMessage) {})
	holdClock := fakeIntakeClock()
	durable.holdClock = holdClock
	if durable.takeHold(ctx); !durable.holds() {
		t.Fatal("control: the holder did not take the delivery durable's hold")
	}
	first := durable.config(durable.tuning)
	if _, err := durable.subscribe(first.DeliverSubject); err != nil {
		t.Fatalf("subscribe the holder's first delivery at %s: %v", first.DeliverSubject, err)
	}
	if _, err := client.JS().AddConsumer(bus.Stream, &first); err != nil {
		t.Fatalf("create the delivery durable: %v", err)
	}
	token := intakeHoldToken{subject: first.DeliverSubject}
	if err := durable.hold.SetToken(ctx, token.String()); err != nil {
		t.Fatalf("record the holder's deliver subject: %v", err)
	}
	durable.recorded, durable.subject = token, first.DeliverSubject
	earlier := delivering(&durable)
	t.Cleanup(func() {
		finalized := make(chan struct{})
		go func() {
			durable.waitFinalizers()
			close(finalized)
		}()
		moveTicks(t, holdClock, intakeFlushWait, func() bool { return closedChannel(finalized) }, func() string {
			return "the holder's finalizer has not released its hold at the row's end"
		})
	})
	t.Cleanup(func() { durable.stop(cancelled()) })

	tries := newHoldTries()
	standby := startIntakeProcessWith(t, pool, natsURL, func(int) bool { return true }, tries.on)
	tries.standBy(t, "the standby, while the holder held the durable", 0)
	from := recorded.count()
	sequences := []uint64{publishMergedPullRequest(t, client, number)}
	testwait.Receive(t, "the first delivery's callback to begin keying the message (control)", keying)

	admitted := make(chan struct{})
	var reached sync.Once
	letPublishGo := make(chan struct{})
	releasePublish := sync.OnceFunc(func() { close(letPublishGo) })
	t.Cleanup(releasePublish)
	hook := func() {
		reached.Do(func() { close(admitted) })
		<-letPublishGo
	}
	earlier.afterHandBackAdmitted.Store(&hook)

	stopping, endStop := context.WithCancel(context.Background())
	defer endStop()
	firstStopped := make(chan struct{})
	go func() {
		durable.StopDelivering(stopping)
		close(firstStopped)
	}()
	waitFor(t, func() bool { return stopReleased(earlier) }, func() string {
		return "control: the first delivery's stop has not reached its wait for the drain to end"
	})
	releaseKeying()
	waitFor(t, func() bool { return closedChannel(admitted) }, func() string {
		return fmt.Sprintf("control: the callback's hand-back has not been admitted: the rule withheld it; logged %q", loggedMessages(logs()))
	})
	endStop()
	testwait.Receive(t, "the first delivery's stop to return once its context ended", firstStopped)
	if closedChannel(earlier.handBacksLanded()) {
		t.Fatal("control: the first delivery's stop returned with no hand-back counted")
	}

	second := durable.config(durable.tuning)
	if _, err := durable.subscribe(second.DeliverSubject); err != nil {
		t.Fatalf("subscribe the holder's second delivery at %s: %v", second.DeliverSubject, err)
	}
	if latest := delivering(&durable); latest == earlier || latest.hold != earlier.hold || latest.handedBack() {
		t.Fatal("control: the holder's second delivery is not a new one under the same hold that handed nothing back")
	}
	stopped := make(chan struct{})
	go func() {
		durable.stop(cancelled())
		close(stopped)
	}()
	moveTicks(t, holdClock, intakeFlushWait, func() bool { return closedChannel(stopped) }, func() string {
		return fmt.Sprintf("the holder's stop has not returned; its hold clock stands at %s, with %v armed", holdClock.Now(), holdClock.Armed())
	})
	if !holdLive(t, pool, durable.holder) {
		t.Fatalf("the stop released its hold while the earlier delivery's admitted hand-back had not been published, so its -NAK goes out after a standby can recreate the durable; events %q", recorded.since(from))
	}
	releasePublish()
	moveTicks(t, holdClock, intakeFlushWait, func() bool { return holdReleased(t, pool) }, func() string {
		return fmt.Sprintf("the holder's finalizer has not released its hold once the hand-back went on; logged %q", loggedMessages(logs()))
	})
	tries.untilDelivering(t, "the standby to take over the hold the holder released")
	waitFor(t, func() bool { return standby.fetches(number) >= 1 }, func() string {
		return fmt.Sprintf("the standby has not started the message the holder left: %s; events %q", consumerState(client), recorded.since(from))
	})
	standby.release()
	requireHandBackBeforeCreation(t, recorded, from, client, sequences)
}

func TestAReleaseAtTheStopSeversNothingForAnEarlierDeliveryStillConfirmingItsHandBack(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	relay := testnats.StartStallRelay(t, natsURL)
	publisher := intakeTestClient(t)
	client, err := bus.Connect([]string{relay.URL()}, bus.WithName(intakeConnectionName))
	if err != nil {
		t.Fatalf("connect the holder through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	handed := make(chan *natsgo.Msg, 1)
	durable := newHeldDurable(tuningFor(t), client, deliveryTestLeases(t, pool), deliveryConsumerConfig, intakeKeyWithoutWindow,
		func(_ *intakeDelivery, message intakeMessage) {
			select {
			case handed <- message.msg:
			default:
			}
		})
	watchers := func() int { return lossWatchers(&durable) }
	if durable.takeHold(ctx); !durable.holds() {
		t.Fatal("control: the holder did not take the delivery durable's hold")
	}
	first := durable.config(durable.tuning)
	if _, err := durable.subscribe(first.DeliverSubject); err != nil {
		t.Fatalf("subscribe the holder's first delivery at %s: %v", first.DeliverSubject, err)
	}
	if _, err := publisher.JS().AddConsumer(bus.Stream, &first); err != nil {
		t.Fatalf("create the delivery durable: %v", err)
	}
	token := intakeHoldToken{subject: first.DeliverSubject}
	if err := durable.hold.SetToken(ctx, token.String()); err != nil {
		t.Fatalf("record the holder's deliver subject: %v", err)
	}
	durable.recorded, durable.subject = token, first.DeliverSubject
	earlier := delivering(&durable)
	t.Cleanup(durable.waitFinalizers)
	t.Cleanup(func() {
		relay.Move()
		durable.stop(cancelled())
	})

	publishMergedPullRequest(t, publisher, 100)
	msg := testwait.Receive(t, "the holder's first delivery to be handed the message (control)", handed)
	admitted := make(chan struct{})
	var reached sync.Once
	letPublishGo := make(chan struct{})
	releasePublish := sync.OnceFunc(func() { close(letPublishGo) })
	t.Cleanup(releasePublish)
	hook := func() {
		reached.Do(func() { close(admitted) })
		<-letPublishGo
	}
	earlier.afterHandBackAdmitted.Store(&hook)
	go earlier.handBackOwn(msg, time.Hour)
	testwait.Receive(t, "the first delivery's hand-back to be admitted (control)", admitted)
	durable.StopDelivering(cancelled())

	earlier.mu.Lock()
	unlockEarlier := sync.OnceFunc(earlier.mu.Unlock)
	t.Cleanup(unlockEarlier)
	releasePublish()
	waitFor(t, func() bool { return durable.handBacksSettled(client) }, func() string {
		return "control: no flush on the moving link confirmed the first delivery's hand-back once nats.go took it"
	})
	if !earlier.sealed || earlier.publishing != 1 || client.CarriesUnconfirmed() {
		t.Fatalf("control: the first delivery is not sealed with its hand-back still counted as landing (sealed %v, publishing %d), or the connection carries a mark no flush confirmed (%v)",
			earlier.sealed, earlier.publishing, client.CarriesUnconfirmed())
	}

	relay.Freeze()
	holderConn := client.Connection()
	if err := writeFiller(holderConn); err != nil {
		t.Fatalf("control: the holder's connection did not write the filler into its socket: %v", err)
	}
	relay.AwaitParked(t)
	second := durable.config(durable.tuning)
	if _, err := durable.subscribe(second.DeliverSubject); err != nil {
		t.Fatalf("subscribe the holder's second delivery at %s: %v", second.DeliverSubject, err)
	}
	if latest := delivering(&durable); latest == earlier || latest.hold != earlier.hold || latest.handedBack() {
		t.Fatal("control: the holder's second delivery is not a new one under the same hold that handed nothing back")
	}
	waitFor(t, func() bool { return watchers() == 2 }, func() string {
		return fmt.Sprintf("control: %d loss watchers run, want 2: the first delivery's, waiting for its hand-back to land, and the second's", watchers())
	})
	testwait.Returns(t, "the holder's stop to return", func() { durable.stop(cancelled()) })
	if !holdLive(t, pool, durable.holder) {
		t.Fatalf("the stop released its hold on a frozen link, where no flush could confirm that its acknowledgements reached the server; logged %q", loggedMessages(logs()))
	}
	waitFor(t, func() bool { return watchers() == 1 }, func() string {
		return fmt.Sprintf("control: %d loss watchers run once the stop returned, want 1: the first delivery's, still waiting for its hand-back to land", watchers())
	})

	answered := make(chan struct{})
	answer := sync.OnceFunc(func() { close(answered) })
	durable.tuning.beforeRelease.Store(&answer)
	relay.Move()
	testwait.Receive(t, "a flush of the stop's finalizer to answer once the link moves", answered)
	waitFor(t, func() bool { return !holdLive(t, pool, durable.holder) }, func() string {
		return fmt.Sprintf("the stop's finalizer did not release the hold once its flush answered; logged %q", loggedMessages(logs()))
	})

	relay.Freeze()
	if err := writeFiller(holderConn); err != nil {
		t.Fatalf("control: the holder's connection did not write the second filler into its socket: %v", err)
	}
	relay.AwaitParked(t)
	unlockEarlier()
	waitFor(t, func() bool { return watchers() == 0 }, func() string {
		return fmt.Sprintf("%d loss watchers still run after the first delivery's hand-back landed", watchers())
	})
	if loggedMessage(logs(), intakeHandBacksSevered) || holderConn.IsClosed() {
		t.Fatalf("the stop released its hold with every hand-back confirmed, and the earlier delivery's loss watcher read the release as a loss and severed the connection (status %v); logged %q",
			holderConn.Status(), loggedMessages(logs()))
	}
}

// A lost hold severs the fresh generation's own connection that carries its unconfirmed hand-back,
// and the hand-back never reaches the durable the next holder delivers from.
//
// In the fresh mode each generation delivers on a connection of its own (subscribeOn), and while its
// take-over is under way the intake's (heldDurable.nats) is another one, nil before the first
// take-over. A take-over cut off between its candidate's create and the record's publish leaves that
// candidate to the next holder, which adopts it and delivers from it under that same name
// (consumernames.Names, heldDurable.adopt): the consumer a late hand-back of the cut-off holder names.
// The row's holder takes the hold by hand and runs its first take-over, with every connection of its
// generations through a relay it can freeze (testnats.StallRelay.Freeze), and holds the take-over
// once the candidate's create has answered (stepCreated). The candidate's delivery is handed one
// message, which its handler leaves unanswered. The row freezes the link, fills the relay's window,
// and has that delivery hand the message back, so the -NAK goes into the socket's own kernel send
// queue. It then refuses the holder's every database statement, so its hold is lost, and requires
// that the loss severs the candidate's connection; it lets the take-over go, which stops there, and
// requires that the next holder delivers from the candidate it adopted. Then it lets the link move,
// waits until the server has handled everything the relay forwarded, and requires that the server
// was sent no -NAK on the candidate (ackWatch), a watch whose control is a -NAK the admin sends. The
// negative control is the loss watcher that confirms and severs on heldDurable.nats, as before the
// fresh mode: it reads that nil client, and the test binary panics.
func TestALostHoldSeversTheFreshGenerationsOwnConnectionSoItsHandBackNeverReachesTheNextHolder(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	kind := durableKinds[0]
	hub, pool := freshRig(t, 0)
	acks := watchAcks(t, hub)
	relay := testnats.StartStallRelay(t, hub.url)
	reader, err := hub.connect(intakeConnectionName)
	if err != nil {
		t.Fatalf("connect the holder's intake: %v", err)
	}
	t.Cleanup(reader.Close)
	handed := make(chan *natsgo.Msg, 1)
	leases := &cuttableLeases{pool: deliveryTestLeases(t, pool)}
	key := func(*natsgo.Msg) (string, *contracts.Envelope, bool) { return "all", nil, true }
	durable := newHeldDurable(tuningFor(t), reader, leases, kind.config, key, func(_ *intakeDelivery, message intakeMessage) {
		select {
		case handed <- message.msg:
		default:
		}
	})
	records := &cuttableStore{inner: dispatchRecords(t, pool)}
	if err := durable.nameFreshly(records, func(name string) (*bus.Client, error) {
		return hub.connectTo([]string{relay.URL()}, name)
	}, nil); err != nil {
		t.Fatalf("name %s freshly: %v", kind.logical, err)
	}
	type createdCandidate struct {
		name     string
		client   *bus.Client
		delivery *intakeDelivery
	}
	created := make(chan createdCandidate, 1)
	var reached sync.Once
	letGo := make(chan struct{})
	release := sync.OnceFunc(func() { close(letGo) })
	durable.freshHook = func(point, name string) error {
		if point != stepCreated {
			return nil
		}
		reached.Do(func() {
			candidate := durable.fresh.candidates[name]
			created <- createdCandidate{name: name, client: candidate.client, delivery: candidate.delivery}
		})
		<-letGo
		return errKilled
	}
	if durable.takeHold(t.Context()); !durable.holds() {
		t.Fatal("control: the holder did not take the durable's hold")
	}
	tookOver := make(chan struct{})
	go func() {
		defer close(tookOver)
		durable.takeOverFresh(context.Background())
	}()
	// Run in reverse: the take-over is let go and has returned, and the link moves, before the
	// holder stops and its finalizer is waited for.
	t.Cleanup(durable.waitFinalizers)
	t.Cleanup(func() {
		release()
		<-tookOver
		relay.Move()
		durable.stop(cancelled())
	})
	next := startDurableProcess(t, hub, pool, kind, freshNames)

	var candidate createdCandidate
	select {
	case candidate = <-created:
	case <-time.After(60 * time.Second):
		t.Fatalf("control: the holder's take-over never created its candidate; logged %q", loggedMessages(logs()))
	}
	if durable.nats != nil || candidate.delivery == nil || candidate.delivery.nats != candidate.client {
		t.Fatal("control: the candidate does not deliver on a connection of its own while the intake holds none")
	}
	sequences := hub.publish(t, kind, 1)
	var msg *natsgo.Msg
	select {
	case msg = <-handed:
	case <-time.After(30 * time.Second):
		t.Fatalf("control: the candidate's delivery was not handed the message at %d", sequences[0])
	}

	relay.Freeze()
	holderConn := candidate.client.Connection()
	if err := writeFiller(holderConn); err != nil {
		t.Fatalf("control: the candidate's connection did not write the filler into its socket: %v", err)
	}
	relay.AwaitParked(t)
	candidate.delivery.handBack(msg)
	select {
	case <-candidate.delivery.handBacksLanded():
	case <-time.After(30 * time.Second):
		t.Fatal("control: the candidate's hand-back did not return within 30 s on the frozen link")
	}
	if !candidate.delivery.handedBack() {
		t.Fatalf("control: the candidate's delivery withheld its hand-back; logged %q", loggedMessages(logs()))
	}
	if err := writtenIntoTheSocket(holderConn); err != nil {
		t.Fatalf("control: nats.go did not write the hand-back into the socket: %v", err)
	}
	requireHandBackStillOnTheHolder(t, relay)

	leases.cut.Store(true)
	records.cut.Store(true)
	waitFor(t, func() bool { return loggedMessage(logs(), intakeHandBacksSevered) && holderConn.IsClosed() }, func() string {
		return fmt.Sprintf("the holder's hold was lost with the candidate's hand-back unconfirmed, and the candidate's connection is not severed (status %v); logged %q",
			holderConn.Status(), loggedMessages(logs()))
	})
	release()
	select {
	case <-tookOver:
	case <-time.After(30 * time.Second):
		t.Fatal("the holder's take-over did not return within 30 s of its stop at the create")
	}
	if current := awaitDelivering(t, hub, pool, kind.logical); current != candidate.name {
		t.Fatalf("control: the next holder delivers from %s, not from the candidate %s it adopts, which the -NAK names", current, candidate.name)
	}
	relay.Move()
	relay.AwaitEnded(t)
	if naks := acks.handBacksTo(t, candidate.name); naks != 0 {
		t.Fatalf("%d -NAK(s) of the candidate's reached the server after its hold was lost, on the consumer the next holder delivers from (handed the message %d time(s)); logged %q",
			naks, next.times(sequences[0]), loggedMessages(logs()))
	}
	// Control: the watch reads a -NAK the admin sends now, so its empty answer above is no blind spot.
	if err := acks.conn.Publish(ackSubject(ackWatchControl)+".1.1.1.1.0", []byte("-NAK")); err != nil {
		t.Fatalf("control: publish a -NAK for the watch: %v", err)
	}
	if naks := acks.handBacksTo(t, ackWatchControl); naks != 1 {
		t.Fatalf("control: the watch read %d of the -NAK the admin sent, want 1", naks)
	}
}

// ackWatch records, on the admin's connection to a fresh hub, every answer the server is sent to a
// consumer of the stream ($JS.ACK...), in the order the server sent them, on one channel that also
// takes the watch's own barrier messages (handBacksTo).
type ackWatch struct {
	conn    *natsgo.Conn
	arrived chan *natsgo.Msg
}

// ackWatchBarrier is the subject of the watch's barrier messages, and ackWatchControl the consumer
// its control -NAK names, which the stream has none of.
const (
	ackWatchBarrier = "testdelivery.ack-watch.barrier"
	ackWatchControl = "ack-watch-control"
)

// ackSubject is the prefix of the answers to consumer.
func ackSubject(consumer string) string { return "$JS.ACK." + bus.Stream + "." + consumer }

// watchAcks starts the watch on hub until the test ends.
func watchAcks(t *testing.T, hub *freshHub) *ackWatch {
	t.Helper()
	conn, _ := hub.admin(t)
	watch := &ackWatch{conn: conn, arrived: make(chan *natsgo.Msg, 4096)}
	for _, subject := range []string{"$JS.ACK." + bus.Stream + ".>", ackWatchBarrier} {
		if _, err := conn.ChanSubscribe(subject, watch.arrived); err != nil {
			t.Fatalf("subscribe to %s: %v", subject, err)
		}
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the answers' watch: %v", err)
	}
	return watch
}

// handBacksTo counts the -NAKs to consumer the watch read since the last call, up to a barrier of
// its own: the server sends the watch each answer as it handles the publish, and handles the
// barrier after, so the count holds every -NAK it had handled when the call began.
func (w *ackWatch) handBacksTo(t *testing.T, consumer string) int {
	t.Helper()
	id := natsgo.NewInbox()
	if err := w.conn.Publish(ackWatchBarrier, []byte(id)); err != nil {
		t.Fatalf("publish the answers' watch's barrier: %v", err)
	}
	naks := 0
	for {
		select {
		case msg := <-w.arrived:
			switch {
			case msg.Subject == ackWatchBarrier && string(msg.Data) == id:
				return naks
			case strings.HasPrefix(msg.Subject, ackSubject(consumer)+".") && bytes.HasPrefix(msg.Data, []byte("-NAK")):
				naks++
			}
		case <-time.After(30 * time.Second):
			t.Fatal("the answers' watch did not read its barrier within 30 s")
		}
	}
}
