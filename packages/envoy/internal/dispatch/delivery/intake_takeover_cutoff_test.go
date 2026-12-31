package delivery

import (
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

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
		info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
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
	info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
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
	awaitReplayHandled(t, publisher, standby.intakeProcess)
	if missing := neverFetched(); len(missing) > 0 {
		t.Fatalf("the standby never fetched pull requests %v, above the durable's ack floor %d; %s", missing, floor, consumerState(publisher))
	}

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
