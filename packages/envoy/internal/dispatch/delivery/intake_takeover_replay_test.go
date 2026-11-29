package delivery

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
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
	// The stop gives the held handler up, and hands its message back, only at its deadline: the
	// default's fifteen seconds would only make the row wait longer for the same hand-back.
	tuningFor(t).stopBudget = 3 * time.Second
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)

	const unsettled = 1
	last := 1 + 3*intakeMaxAckPending
	holder := startIntakeProcess(t, pool, natsURL, func(number int) bool { return number == unsettled })
	awaitBoundDurable(t, publisher)

	sequences := make(map[int]uint64, last)
	for number := 1; number <= last; number++ {
		sequences[number] = publishMergedPullRequest(t, publisher, number)
	}
	waitFor(t, 30*time.Second, func() bool {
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
	holder.stop()

	waitFor(t, 30*time.Second, func() bool { return standby.fetches(unsettled) > 0 }, func() string {
		return fmt.Sprintf("the standby never handled pull request %d, which the stopped holder handed back: standby %v; %s",
			unsettled, fetchesOf(standby, pullRequests(last)), consumerState(publisher))
	})
	awaitEverythingAcknowledged(t, publisher)
	// A redelivery still on its way once the durable reads settled would arrive within this.
	time.Sleep(2 * time.Second)

	var repeats []int
	for number := 1; number <= last; number++ {
		if standby.fetches(number) > 0 {
			repeats = append(repeats, number)
		}
	}
	t.Logf("the standby was delivered again pull requests %v of the %d the holder was delivered", repeats, last)
	if standby.fetches(unsettled) == 0 {
		t.Errorf("pull request %d, which the holder handed back, never reached the standby: %s", unsettled, consumerState(publisher))
	}
	if len(repeats) > intakeMaxAckPending {
		t.Errorf("the take-over delivered %d of the holder's messages again, pull requests %v, more than the durable's in-flight window of %d: stream sequences %v; %s",
			len(repeats), repeats, intakeMaxAckPending, sequences, consumerState(publisher))
	}
}

// pullRequests is the numbers 1 to last, for a failure message (fetchesOf).
func pullRequests(last int) []int {
	numbers := make([]int, last)
	for i := range numbers {
		numbers[i] = i + 1
	}
	return numbers
}
