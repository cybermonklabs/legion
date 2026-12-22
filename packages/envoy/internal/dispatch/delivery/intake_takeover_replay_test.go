package delivery

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A take-over of a durable whose first delivery its holder left unsettled for its whole term, and
// acknowledged every delivery after it, delivers to the new holder again at most the durable's
// in-flight window (intakeMaxAckPending) of the messages the holder was delivered, and loses none
// of them.
//
// The holder's GitHub holds the fetch of pull request 1 for the whole of the holder's term, and
// each pull request has a key of its own (intakeKey), so the holder handles every pull request
// after it, up to 1 + 3*intakeMaxAckPending, in the in-flight slots pull request 1 leaves free.
// The server moves the durable's ack floor only in delivery order, so the floor stays below pull
// request 1 while the durable's delivered sequence runs on to the last pull request, more than
// twice intakeMaxAckPending past the floor. A standby starts and stands by; the holder then stops
// as a rolling release stops it, gives the held handler up at its stop's deadline and hands pull
// request 1 back, and the standby takes the durable over. Each pull request the standby fetches
// was delivered to the holder already, so each is one the take-over delivered again. A take-over
// that creates the durable again at its floor delivers every one of them again and fails the row;
// one that keeps the durable delivers again only pull request 1, which the durable still owed.
func TestATakeOverAfterAFirstDeliveryLeftUnsettledDeliversAtMostTheInFlightWindowAgain(t *testing.T) {
	t.Parallel()
	// Give up the held handler at the same stop budget, on the intake's fake clock.
	tuningFor(t).stopBudget = 3 * time.Second
	stopClock := fakeIntakeClock()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)
	answers := durableAnswers(t, publisher)

	const unsettled = 1
	last := 1 + 3*intakeMaxAckPending
	holder := startIntakeProcessWith(t, pool, natsURL, func(number int) bool { return number == unsettled }, func(intake *Intake) {
		intake.clock = stopClock
	})
	// Also release before runIntake's cleanup if the stop never gives the handler up.
	t.Cleanup(holder.release)
	awaitBoundDurable(t, publisher)

	sequences := make(map[int]uint64, last)
	for number := 1; number <= last; number++ {
		sequences[number] = publishMergedPullRequest(t, publisher, number)
	}
	waitFor(t, func() bool {
		if holder.fetches(unsettled) != 1 {
			return false
		}
		for number := unsettled + 1; number <= last; number++ {
			if holder.fetches(number) == 0 {
				return false
			}
		}
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && info.AckFloor.Stream == sequences[unsettled]-1 &&
			info.Delivered.Stream == sequences[last] && info.NumAckPending == 1
	}, func() string {
		return fmt.Sprintf("the row is not arranged: the holder must hold pull request %d unsettled and have handled 2 to %d, with the durable's ack floor at %d, its delivered sequence at %d and one message awaiting an ack; the holder fetched %v; %s",
			unsettled, last, sequences[unsettled]-1, sequences[last], fetchesOf(holder, pullRequests(last)), consumerState(publisher))
	})

	standby := startIntakeProcess(t, pool, natsURL, nil)
	stopped := make(chan struct{})
	go func() {
		holder.stop()
		close(stopped)
	}()
	stopDeadline := stopClock.Now().Add(tuningFor(t).stopBudget)
	stopClock.AwaitArmedAt(t, "the holder's stop deadline, armed as its Run's context ended", stopDeadline)
	// The deadline is armed as Run's context ends, before the stop drains. A give-up at the
	// deadline before NATS has taken the drain would have its hand-back withheld (mayHandBack), so
	// the clock moves only once the drain is taken, the order the real stop budget gives.
	delivery := subscribedDelivery(holder.intake)
	waitFor(t, func() bool {
		delivery.mu.Lock()
		defer delivery.mu.Unlock()
		return delivery.handBackAllowed
	}, func() string { return "the holder's stop never had NATS take its drain: " + consumerState(publisher) })
	stopClock.Set(stopDeadline)
	testwait.Receive(t, "the holder's stop to give up its handler and hand its message back", stopped)

	waitFor(t, func() bool { return standby.fetches(unsettled) > 0 }, func() string {
		return fmt.Sprintf("the standby never handled pull request %d, which the stopped holder handed back: standby %v; %s",
			unsettled, fetchesOf(standby, pullRequests(last)), consumerState(publisher))
	})
	awaitReplayHandled(t, publisher, standby)
	handedBack := false
	for _, answer := range answersOnceAcknowledged(t, answers, last) {
		if strings.HasPrefix(answer, "-NAK") {
			handedBack = true
		}
	}
	if !handedBack {
		t.Error("the holder's stop did not hand its unsettled message back")
	}

	var repeats []int
	for number := 1; number <= last; number++ {
		if standby.fetches(number) > 0 {
			repeats = append(repeats, number)
		}
	}
	t.Logf("the standby was delivered again pull requests %v of the %d the holder was delivered", repeats, last)
	if len(repeats) > intakeMaxAckPending {
		t.Errorf("the take-over delivered %d of the holder's messages again, pull requests %v, more than the durable's in-flight window of %d: stream sequences %v; %s",
			len(repeats), repeats, intakeMaxAckPending, sequences, consumerState(publisher))
	}
}

// A take-over that keeps the durable of a holder that was killed delivers to the new holder again
// at most the durable's in-flight window (intakeMaxAckPending) of the messages the holder was
// delivered, and fetches first within intakeHoldTTL plus one durableBindInterval of the holder's
// last renewal on the standby's hold clock: the bound held_durable.go states for a holder that dies,
// less the time Postgres, NATS and the machine take to answer.
//
// The holder handles and acknowledges pull requests 1 to 3, so the durable's ack floor reaches
// pull request 3. Its GitHub holds the fetch of pull request 4, and it handles and acknowledges
// every pull request after it, up to 4 + 3*intakeMaxAckPending, in the in-flight slots pull
// request 4 leaves free, so the durable's delivered sequence runs on to the last pull request, more
// than intakeMaxAckPending past the floor. A standby starts and stands by. The holder is then
// killed inside the answer of a renewal on its fake hold clock: its lease pool fails every
// statement from then on, and its NATS connection closes, so the durable is no longer push-bound.
// The row waits for the renewal loop to confirm the answer, moves the holder through its loss
// deadline and handler margin, and lapses its database row (lapseHoldRow). The standby takes the
// durable over at the lapse: takeOverStart asks to keep a durable delivered more than
// intakeMaxAckPending past its floor, and takeOver keeps one no subscriber is bound to
// (keptConfig, keepDurable), whose update moves pull request 4, the one message still awaiting an
// ack, to the standby at once.
//
// The bound is read on the standby's hold clock, as the cut-off row reads it
// (TestATakeOverOfACutOffHolderDeliversAgainOnlyWhatLiesAboveItsFloor): on loaded CI runners the
// take-over's statements take seconds the bound cannot give them. The standby is a lapse standby
// (startLapseStandby): its try as it starts arms its lapse timer to the lapse it read. After lapsing
// the holder's database row, the row moves the standby's clock there (takeOverAtLapse), and reads
// that clock as the standby's GitHub counts its first fetch.
//
// The row fails when the take-over did not keep the durable: a bind logged after the kill does not
// say kept, or the durable's creation time changed. It fails when the standby was delivered again
// more than intakeMaxAckPending of the pull requests, every one of which the holder was delivered,
// or never pull request 4, and when the standby's first fetch came later than the bound on its
// clock.
//
// The negative controls are applied by go test -overlay: takeOverStart never asking to keep the
// durable makes the take-over create it again at the sequence after its floor, so its bind does not
// say kept and every pull request from 4 on reaches the standby again; an update that fails its
// first four tries (keepDurable's update step) waits 3.75 s between them on the hold clock, before
// the update lands, so pull request 4 reaches the standby past the bound.
func TestATakeOverThatKeepsTheDurableOfAKilledHolderReplacesItWithinTheStatedBound(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)

	const (
		acknowledged = 3
		unsettled    = acknowledged + 1
	)
	last := unsettled + 3*intakeMaxAckPending
	holderTries := newHoldTries()
	var renewals *holdRenewals
	holder := startIntakeProcessWith(t, pool, natsURL, func(number int) bool { return number == unsettled }, func(intake *Intake) {
		holderTries.on(intake)
		renewals = &holdRenewals{DurableLeases: intake.leases, ticks: watchRenewalTicks(holderTries, intake)}
		intake.leases = renewals
	})
	awaitBoundDurable(t, publisher)
	if !holderTries.first(t, "the holder's try as it started") {
		t.Fatal("the row is not arranged: the holder did not take the durable over")
	}
	tick := renewals.ticks.next(t, "the holder's renewal loop to arm its first renewal")
	keepHoldRowLive(t, pool, holder.intake.holder)
	sequences := make(map[int]uint64, last)
	for number := 1; number <= last; number++ {
		sequences[number] = publishMergedPullRequest(t, publisher, number)
	}
	waitFor(t, func() bool {
		if holder.fetches(unsettled) != 1 {
			return false
		}
		for number := 1; number <= last; number++ {
			if holder.fetches(number) == 0 {
				return false
			}
		}
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && info.AckFloor.Stream == sequences[acknowledged] &&
			info.Delivered.Stream == sequences[last] && info.NumAckPending == 1
	}, func() string {
		return fmt.Sprintf("the row is not arranged: the holder must have handled pull requests 1 to %d and hold %d unsettled, with the durable's ack floor at %d (pull request %d), its delivered sequence at %d and one message awaiting an ack; the holder fetched %v; %s",
			last, unsettled, sequences[acknowledged], acknowledged, sequences[last], fetchesOf(holder, pullRequests(last)), consumerState(publisher))
	})
	standby, lapse := startLapseStandby(t, pool, natsURL, lapseStandbyPoll)
	renewed := lapse.Add(-intakeHoldTTL)

	killed := make(chan struct{})
	holder.leases.afterNextRenewal(func() {
		holder.leases.cut.Store(true)
		holder.client.Close()
		close(killed)
	})
	if renewal := renewals.next(t, tick.at, tick.at.Add(intakeHoldRenew), "the renewal at which the holder is killed"); renewal.err != nil || renewal.rows != 1 {
		t.Fatalf("the row is not arranged: the killed holder's renewal affected %d rows: %v", renewal.rows, renewal.err)
	}
	testwait.Receive(t, "the confirmed renewal to kill the holder", killed)
	kill := time.Now()
	renewedWall := readHold(t, ctx, pool).landed()
	deadline := loseHold(t, holderTries.clock, holder.intake)
	passLossMargin(t, holderTries.clock, holder.intake, deadline)
	lapseHoldRow(t, pool, holder.intake.holder)
	waitFor(t, func() bool {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && !info.PushBound
	}, func() string {
		return "the row is not arranged: the killed holder's closed connection is still push-bound: " + consumerState(publisher)
	})
	before, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read the durable after the kill: %v", err)
	}
	if before.AckFloor.Stream != sequences[acknowledged] || before.NumAckPending != 1 {
		t.Fatalf("the row is not arranged: after the kill the durable's ack floor must be %d (pull request %d) with one message awaiting an ack: %s",
			sequences[acknowledged], acknowledged, consumerState(publisher))
	}

	standby.takeOverAtLapse(t, ctx, pool, lapse, func() string { return consumerState(publisher) })
	first := testwait.Receive(t, "the standby's first fetch since it took the durable over", standby.fetched)
	took := first.hold.Sub(renewed)
	waitFor(t, func() bool { return standby.fetches(unsettled) > 0 }, func() string {
		return fmt.Sprintf("the standby never fetched pull request %d, which the killed holder left awaiting an ack: %s", unsettled, consumerState(publisher))
	})
	awaitReplayHandled(t, publisher, standby.intakeProcess)
	after, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read the durable after the take-over: %v", err)
	}

	var binds []map[string]any
	for _, record := range logs() {
		stamp, _ := record["time"].(string)
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if record["msg"] == "dispatch delivery: NATS consumer bound" && err == nil && at.After(kill) {
			binds = append(binds, record)
		}
	}
	kept := len(binds) > 0
	for _, record := range binds {
		if record["kept"] != true {
			kept = false
		}
	}
	var repeats []int
	for number := 1; number <= last; number++ {
		if standby.fetches(number) > 0 {
			repeats = append(repeats, number)
		}
	}
	t.Logf("the standby's first fetch came %s after the renewal its read found on its hold clock, and %s after the killed holder's last renewal on the wall clock; it was delivered again pull requests %v of the %d the holder was delivered; binds logged after the kill %v; %s",
		took, first.wall.Sub(renewedWall).Round(time.Millisecond), repeats, last, binds, consumerState(publisher))
	if !kept || !after.Created.Equal(before.Created) {
		t.Errorf("the take-over did not keep the durable: the binds logged after the kill are %v, want at least one and each to say kept, and the durable was created at %s before the kill and at %s after the take-over",
			binds, before.Created, after.Created)
	}
	if len(repeats) > intakeMaxAckPending {
		t.Errorf("the take-over delivered %d of the holder's messages again, pull requests %v, more than the durable's in-flight window of %d: stream sequences %v; %s",
			len(repeats), repeats, intakeMaxAckPending, sequences, consumerState(publisher))
	}
	if bound := intakeHoldTTL + durableBindInterval; took > bound {
		t.Errorf("the standby's first fetch came %s after the killed holder's last renewal its read found, on its hold clock; want within intakeHoldTTL plus one durableBindInterval (%s)",
			took, bound)
	}
}

// awaitReplayHandled orders the replay snapshot after the server has acknowledged every published
// message and the standby has drained its subscription's callbacks and finished their handlers.
// The floors alone do not wait for local work: a duplicate may already be buffered when an
// earlier handling acknowledges its sequence. DrainSubscription first removes server interest,
// then lets every buffered callback admit its message before closing the subscription. It does
// not stop the keyed runner, so every admitted handler still runs before the idle boundary.
func awaitReplayHandled(t *testing.T, publisher *bus.Client, standby *intakeProcess) {
	t.Helper()
	awaitEverythingAcknowledged(t, publisher)
	conn := standby.client.Connection()
	reconnects := conn.Stats().Reconnects
	// nats.go's drain ignores its own flush's error, so a flush checked here first has the client
	// read every delivery the server sent before its answer.
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the standby's replay connection: %v", err)
	}
	delivery := subscribedDelivery(standby.intake)
	draining, err := standby.client.DrainSubscription(delivery.sub)
	if err != nil || draining == nil {
		t.Fatalf("drain the standby's replay callbacks: subscription %v, error %v", draining, err)
	}
	waitFor(t, func() bool { return !draining.IsValid() && keyedRunnerIdle(standby.intake) }, func() string {
		return "the standby's replay callbacks, handlers or their answers to NATS have not returned: " + consumerState(publisher)
	})
	if standby.client.Connection() != conn || !conn.IsConnected() || conn.Stats().Reconnects != reconnects {
		t.Fatal("the standby's replay connection was lost while draining, so buffered deliveries may have been dropped")
	}
}

// pullRequests is the numbers 1 to last.
func pullRequests(last int) []int {
	numbers := make([]int, last)
	for i := range numbers {
		numbers[i] = i + 1
	}
	return numbers
}
