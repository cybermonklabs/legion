package delivery

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A take-over of a durable whose holder was cut off, rather than stopped or killed, with its first
// delivery left unsettled for its whole term and every later delivery acknowledged, delivers to
// the new holder again at most the durable's in-flight window (intakeMaxAckPending) of the
// messages the holder was delivered, as every take-over by this build does.
//
// The holder is cut off as a node that loses its network leaves it: its lease pool fails every
// statement, so its hold lapses, and its NATS connection is frozen (testnats.StallRelay.Freeze),
// open on the server's side with nothing moving on it. The server keeps the holder's interest in
// the durable's deliver subject until its pings to that connection go unanswered, two minutes
// apart at the server's default, so the durable still reads push-bound to the holder when the
// standby takes it over at the hold's lapse. The holder's GitHub holds the fetch of pull request 1
// for its whole term, and it handles every pull request after it, up to 1 + 3*intakeMaxAckPending,
// in the in-flight slots pull request 1 leaves free, so the durable's ack floor stays below pull
// request 1 while its delivered sequence runs on to the last one. Each pull request the standby
// fetches was delivered to the holder already, so each is one the take-over delivered again.
func TestATakeOverOfACutOffHolderWithItsFirstDeliveryUnsettledDeliversAtMostTheInFlightWindowAgain(t *testing.T) {
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)
	relay := testnats.StartStallRelay(t, natsURL)

	const unsettled = 1
	last := 1 + 3*intakeMaxAckPending
	holder := startIntakeProcess(t, pool, relay.URL(), func(number int) bool { return number == unsettled })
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

	relay.Freeze()
	holder.leases.cut.Store(true)
	t.Logf("the holder is cut off: %s", consumerState(publisher))

	waitFor(t, 40*time.Second, func() bool { return standby.fetches(unsettled) > 0 }, func() string {
		return fmt.Sprintf("the standby never handled pull request %d, which the cut-off holder left unsettled: standby %v; %s",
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
	t.Logf("the standby was delivered again pull requests %v of the %d the cut-off holder was delivered", repeats, last)
	if len(repeats) > intakeMaxAckPending {
		t.Errorf("the take-over delivered %d of the cut-off holder's messages again, pull requests %v, more than the durable's in-flight window of %d: stream sequences %v; %s",
			len(repeats), repeats, intakeMaxAckPending, sequences, consumerState(publisher))
	}
}
