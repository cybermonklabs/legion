package delivery

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A take-over of a durable whose holder was cut off, rather than stopped or killed, delivers to the
// new holder again every message above the durable's ack floor and none at or below it, loses no
// message, and replaces the holder within intakeHoldTTL plus one durableBindInterval of the
// holder's last renewal, the bound held_durable.go states for a holder that dies.
//
// The holder is cut off as a node that loses its network leaves it: its lease pool fails every
// statement, so its hold lapses, and its NATS connection is frozen (testnats.StallRelay.Freeze),
// open on the server's side: past a read already waiting in each direction, nothing moves on it.
// The server keeps the holder's interest in the durable's deliver subject until its pings to that
// connection go unanswered, two minutes apart at the server's default, so the durable still reads
// push-bound to the holder when the standby takes it over at the hold's lapse. nats-server refuses
// to move a deliver subject that still has interest, so the take-over creates the durable again at
// the sequence after its floor (takeOver, takeOverStart). The cut runs the instant a renewal of the
// holder's hold has landed (cuttableLeases.afterNextRenewal), so no renewal lands after it, and the
// hold's row, read after it, says when the holder's last renewal landed.
//
// The holder handles and acknowledges pull requests 1 to 3, so the floor reaches pull request 3.
// Its GitHub holds the fetch of pull request 4, stored right after pull request 3, and it handles
// and acknowledges every pull request after it, up to 4 + 3*intakeMaxAckPending, in the in-flight
// slots pull request 4 leaves free. The server moves the floor only in delivery order, so the floor
// stays at pull request 3 while the durable's delivered sequence runs on to the last pull request.
// Nothing acknowledges after the cut, so the floor the row reads right after it is the floor the
// take-over reads. The row fails on a pull request at or below the floor that the standby fetched,
// on one above it that the standby never fetched, and when the standby's first fetch came later
// than the bound after the holder's last renewal. The pull requests above the floor that the
// standby fetched again are logged and counted against no window.
//
// The negative controls are applied by go test -overlay to takeOverStart's start in
// takeover_start.go, withinStream(floor+1, ends): withinStream(floor, ends) creates the durable at
// its floor, so pull request 3 reaches the standby again; withinStream(floor+2, ends) creates it
// past pull request 4, which then never reaches the standby.
func TestATakeOverOfACutOffHolderDeliversAgainOnlyWhatLiesAboveItsFloor(t *testing.T) {
	// Not parallel: it holds the standby's first fetch to intakeHoldTTL plus one durableBindInterval
	// (17 s) after the cut-off holder's last renewal, on the wall clock, which load could break.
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
	holder := startIntakeProcess(t, pool, relay.URL(), func(number int) bool { return number == unsettled })
	awaitBoundDurable(t, publisher)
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
	standby := startIntakeProcess(t, pool, natsURL, nil)

	cutOff := make(chan struct{})
	holder.leases.afterNextRenewal(func() {
		relay.Freeze()
		holder.leases.cut.Store(true)
		close(cutOff)
	})
	select {
	case <-cutOff:
	case <-time.After(2 * intakeHoldRenew):
		t.Fatalf("no renewal of the holder's hold landed within %s, so the row never cut the holder off: %s", 2*intakeHoldRenew, consumerState(publisher))
	}
	renewed := readHold(t, ctx, pool).landed()
	info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read the durable after the cut: %v", err)
	}
	floor := info.AckFloor.Stream
	if floor != sequences[acknowledged] || info.NumAckPending != 1 {
		t.Fatalf("the row is not arranged: after the cut the durable's ack floor must be %d (pull request %d) with one message awaiting an ack: %s",
			sequences[acknowledged], acknowledged, consumerState(publisher))
	}
	t.Logf("the holder is cut off: the durable's ack floor is %d, pull request %d's: %s", floor, acknowledged, consumerState(publisher))

	var firstFetch time.Time
	waitFor(t, func() bool {
		for number := 1; number <= last; number++ {
			if standby.fetches(number) > 0 {
				firstFetch = time.Now()
				return true
			}
		}
		return false
	}, func() string {
		return fmt.Sprintf("the standby fetched no pull request since the cut: the durable's ack floor was %d; %s", floor, consumerState(publisher))
	})
	took := firstFetch.Sub(renewed)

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
	awaitEverythingAcknowledged(t, publisher)
	// Room for a redelivery still on its way once the durable reads settled.
	time.Sleep(2 * time.Second)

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
	missing := neverFetched()
	t.Logf("the durable's ack floor was %d (pull request %d); the standby fetched again pull requests %v above it and %v at or below it, and never fetched %v above it; its first fetch came %s after the holder's last renewal; standby fetches %v; stream sequences %v; %s",
		floor, acknowledged, repeatsAbove, repeatsAtOrBelow, missing, took.Round(time.Millisecond), fetchesOf(standby, pullRequests(last)), sequences, consumerState(publisher))
	if len(repeatsAtOrBelow) > 0 {
		t.Errorf("the take-over delivered again pull requests %v, at or below the durable's ack floor %d", repeatsAtOrBelow, floor)
	}
	if len(missing) > 0 {
		t.Errorf("pull requests %v, above the durable's ack floor %d, never reached the standby", missing, floor)
	}
	if bound := intakeHoldTTL + durableBindInterval; took > bound {
		t.Errorf("the standby's first fetch came %s after the cut-off holder's last renewal; want within intakeHoldTTL plus one durableBindInterval (%s)",
			took.Round(time.Millisecond), bound)
	}
}
