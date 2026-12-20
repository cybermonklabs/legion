package delivery

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A take-over of a durable whose holder was cut off, rather than stopped or killed, delivers to the
// new holder again every message above the durable's ack floor and none at or below it, loses no
// message, and fetches first within intakeHoldTTL plus one durableBindInterval of the holder's last
// renewal on the standby's hold clock: the bound held_durable.go states for a holder that dies, less
// the time Postgres, NATS and the machine take to answer.
//
// The holder is cut off as a node that loses its network leaves it: its lease pool fails every
// statement, so its hold lapses, and its NATS connection is frozen (testnats.StallRelay.Freeze),
// open on the server's side: past a read already waiting in each direction, nothing moves on it.
// The server keeps the holder's interest in the durable's deliver subject until its pings to that
// connection go unanswered, two minutes apart at the server's default, so the durable still reads
// push-bound to the holder when the standby takes it over at the hold's lapse. nats-server refuses
// to move a deliver subject that still has interest, so the take-over creates the durable again at
// the sequence after its floor (takeOver, takeOverStart). The holder's hold clock is a fake. The cut
// runs inside its first renewal's answer; the row waits for the renewal loop to confirm that answer.
//
// The bound is read on the standby's hold clock (heldDurable.holdClock), a fake only the row moves
// (holdTries), and not on the wall clock. held_durable.go states the bound only while Postgres
// answers the take-over's statements, and on loaded CI runners those answers took longer than the
// two seconds the bound leaves past the lapse: the row failed at 17.158 s and 18.607 s with every
// other check holding. On the fake the row checks what the take-over's code decides: that the
// standby's lapse timer fires at the lapse its read found and takes the durable over, and that the
// waits the take-over makes on that clock before the first fetch, its tries and the backoff between
// a step's tries (retryHeld), fit in one durableBindInterval. The time Postgres, NATS and the
// machine take counts for nothing on it. The bounds of runBeforeTakeOver and of the take of the
// consumer lease (duty.Exclusive) run on the wall clock, so one that ends leaves the try at the
// lapse standing by, and fails the row.
//
// The standby is a lapse standby (startLapseStandby), which polls only every lapseStandbyPoll, so
// its one try between its first and the bound is its lapse timer's (heldDurable.run). Its first try,
// as it starts, finds the holder's hold live and arms the timer to the lapse it read, intakeHoldTTL
// after the renewal it read. After cutting renewals, the row moves the holder through its loss
// deadline and handler margin, then lapses its database row (lapseHoldRow). The frozen connection
// stays push-bound. The row moves the standby to its armed lapse (takeOverAtLapse), and reads that
// clock as the standby's GitHub counts its first fetch (intakeProcess.fetching). On the standby's
// clock the holder renewed last at the renewal its read found: the renewal after it does not move
// that clock. A try at the lapse that leaves the standby standing by fails the row, since no poll
// comes before the bound.
//
// The holder handles and acknowledges pull requests 1 to 3, so the floor reaches pull request 3.
// Its GitHub holds the fetch of pull request 4, stored right after pull request 3, and it handles
// and acknowledges every pull request after it, up to 4 + 3*intakeMaxAckPending, in the in-flight
// slots pull request 4 leaves free. The server moves the floor only in delivery order, so the floor
// stays at pull request 3 while the durable's delivered sequence runs on to the last pull request.
// Nothing acknowledges after the cut, so the floor the row reads right after it is the floor the
// take-over reads. The row fails on a pull request at or below the floor that the standby fetched,
// on one above it that the standby never fetched, and when the standby's first fetch came later
// than the bound on its clock. The pull requests above the floor that the standby fetched again
// are logged and counted against no window.
//
// The negative controls are applied by go test -overlay to takeOverStart's start in
// takeover_start.go, withinStream(floor+1, ends): withinStream(floor, ends) creates the durable at
// its floor, so pull request 3 reaches the standby again; withinStream(floor+2, ends) creates it
// past pull request 4, which then never reaches the standby. The bound's own control is applied
// the same way to subscribeHeld in held_durable_takeover.go: a bind that fails its first four tries
// waits 3.75 s between them on the hold clock (takeOverBackoff), before the durable is created, so
// the standby's first fetch comes past the bound.
func TestATakeOverOfACutOffHolderDeliversAgainOnlyWhatLiesAboveItsFloor(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)
	relay := testnats.StartStallRelay(t, natsURL)

	const (
		acknowledged = 3
		unsettled    = acknowledged + 1
	)
	last := unsettled + 3*intakeMaxAckPending
	holderTries := newHoldTries()
	var renewals *holdRenewals
	holder := startIntakeProcessWith(t, pool, relay.URL(), func(number int) bool { return number == unsettled }, func(intake *Intake) {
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
	// The negative control withinStream(floor+2, ends) fails the row only when pull request 4 is
	// stored right after pull request 3.
	if sequences[unsettled] != sequences[acknowledged]+1 {
		t.Fatalf("the row is not arranged: pull request %d is stored at %d, not right after pull request %d at %d: stream sequences %v",
			unsettled, sequences[unsettled], acknowledged, sequences[acknowledged], sequences)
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

	cutOff := make(chan struct{})
	holder.leases.afterNextRenewal(func() {
		relay.Freeze()
		holder.leases.cut.Store(true)
		close(cutOff)
	})
	if renewal := renewals.next(t, tick.at, tick.at.Add(intakeHoldRenew), "the renewal at which the holder is cut off"); renewal.err != nil || renewal.rows != 1 {
		t.Fatalf("the row is not arranged: the cut-off renewal affected %d rows: %v", renewal.rows, renewal.err)
	}
	testwait.Receive(t, "the confirmed renewal to cut the holder off", cutOff)
	// Park the relay's already-waiting read before loss can send a drain. The frozen holder
	// must retain its server-side subscription throughout the take-over.
	if err := holder.client.Connection().Publish("testdelivery.cutoff.park", nil); err != nil {
		t.Fatalf("park the frozen holder's link: %v", err)
	}
	if err := writtenIntoTheSocket(holder.client.Connection()); err != nil {
		t.Fatalf("write the frozen holder's park message: %v", err)
	}
	relay.AwaitParked(t)
	renewedWall := readHold(t, ctx, pool).landed()
	deadline := loseHold(t, holderTries.clock, holder.intake)
	passLossMargin(t, holderTries.clock, holder.intake, deadline)
	lapseHoldRow(t, pool, holder.intake.holder)
	info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read the durable after the cut: %v", err)
	}
	floor := info.AckFloor.Stream
	if !info.PushBound {
		t.Fatal("the row is not arranged: the cut-off holder's frozen connection is no longer push-bound")
	}
	if floor != sequences[acknowledged] || info.NumAckPending != 1 {
		t.Fatalf("the row is not arranged: after the cut the durable's ack floor must be %d (pull request %d) with one message awaiting an ack: %s",
			sequences[acknowledged], acknowledged, consumerState(publisher))
	}
	t.Logf("the holder is cut off: the durable's ack floor is %d, pull request %d's: %s", floor, acknowledged, consumerState(publisher))

	standby.takeOverAtLapse(t, ctx, pool, lapse, func() string { return consumerState(publisher) })
	first := testwait.Receive(t, "the standby's first fetch since it took the durable over", standby.fetched)
	took := first.hold.Sub(renewed)

	var above []int
	for number := 1; number <= last; number++ {
		if sequences[number] > floor {
			above = append(above, number)
		}
	}
	neverFetched := func() []int {
		var missing []int
		for _, number := range above {
			if standby.fetches(number) == 0 {
				missing = append(missing, number)
			}
		}
		return missing
	}
	waitFor(t, func() bool { return len(neverFetched()) == 0 }, func() string {
		return fmt.Sprintf("the standby never fetched pull requests %v, above the durable's ack floor %d; %s", neverFetched(), floor, consumerState(publisher))
	})
	awaitReplayHandled(t, publisher, standby.intakeProcess)

	var repeatsAbove, repeatsAtOrBelow []int
	for number := 1; number <= last; number++ {
		if standby.fetches(number) == 0 {
			continue
		}
		if sequences[number] <= floor {
			repeatsAtOrBelow = append(repeatsAtOrBelow, number)
		} else {
			repeatsAbove = append(repeatsAbove, number)
		}
	}
	t.Logf("the durable's ack floor was %d (pull request %d); the standby fetched again pull requests %v above it and %v at or below it; its first fetch came %s after the renewal its read found on its hold clock, and %s after the holder's last renewal on the wall clock; standby fetches %v; stream sequences %v; %s",
		floor, acknowledged, repeatsAbove, repeatsAtOrBelow, took, first.wall.Sub(renewedWall).Round(time.Millisecond), fetchesOf(standby.intakeProcess, pullRequests(last)), sequences, consumerState(publisher))
	if len(repeatsAtOrBelow) > 0 {
		t.Errorf("the take-over delivered again pull requests %v, at or below the durable's ack floor %d", repeatsAtOrBelow, floor)
	}
	if bound := intakeHoldTTL + durableBindInterval; took > bound {
		t.Errorf("the standby's first fetch came %s after the cut-off holder's last renewal its read found, on its hold clock; want within intakeHoldTTL plus one durableBindInterval (%s)",
			took, bound)
	}
}
