package delivery

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A take-over of a durable whose holder was cut off, rather than stopped or killed, delivers to the
// new holder again every message above the durable's ack floor and none at or below it, loses no
// message, and delivers to the new holder within intakeHoldTTL plus one durableBindInterval of the
// holder's last renewal, the bound held_durable.go states for a holder that dies (INFRA-6328's R1
// and R7, check c-e-replay). The standby's try that takes the hold binds the durable, so the
// standby waits for no later try, as it would if the take-over had to wait for the cut-off holder's
// interest to go.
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
// take-over reads. The row fails when the standby's try that took the hold ended without the
// durable bound to it, when the standby's first delivery came later than the bound after the
// holder's last renewal, on a pull request at or below the floor that the standby fetched, and on
// one above it that the standby never fetched. The pull requests above the floor that the standby
// fetched again are logged and counted against no window.
//
// The first delivery is the first message a delivery's callback receives on a deliver subject other
// than the cut-off holder's (intakeTuning.received). Past the hold's lapse at intakeHoldTTL, the
// bound leaves one durableBindInterval for the standby's statements and JetStream requests made one
// after another: the hold's read and take, the consumer lease, the reads of the durable and the
// stream's ends, the take-over's start, the delete and the create (attempt, takeOver,
// finishTakeOver). The first fetch, which the handler makes after its own head write and CI bucket
// read, is logged too. On a loaded CI leg the first fetch came 17.106 s, 17.158 s and 17.602 s
// after the last renewal, every step answered on its first try (INFRA-6469).
//
// The negative controls are applied by go test -overlay to takeOverStart's start in
// takeover_start.go, withinStream(floor+1, ends): withinStream(floor, ends) creates the durable at
// its floor, so pull request 3 reaches the standby again; withinStream(floor+2, ends) creates it
// past pull request 4, which then never reaches the standby.
func TestATakeOverOfACutOffHolderDeliversAgainOnlyWhatLiesAboveItsFloor(t *testing.T) {
	// Not parallel: it gives a renewal of the holder's hold 2*intakeHoldRenew on the wall clock to land
	// before it cuts the holder off, which the load of the package's parallel tests could delay.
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
	tries := &standbyTries{}
	standby := startIntakeProcessWith(t, pool, natsURL, nil, func(intake *Intake) {
		onOwnTries(intake, func() { tries.add(intake.heldDurable.hold != nil, intakeDelivers(intake)) })
	})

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
	// The standby's first delivery: the first message any delivery's callback receives on a deliver
	// subject other than the cut-off holder's, which nothing but the standby's take-over binds.
	var deliveries sync.Mutex
	var firstDelivery time.Time
	received := func(subject string) {
		if subject == info.Config.DeliverSubject {
			return
		}
		deliveries.Lock()
		defer deliveries.Unlock()
		if firstDelivery.IsZero() {
			firstDelivery = time.Now()
		}
	}
	standby.intake.tuning.received.Store(&received)

	var taking standbyTry
	waitFor(t, func() bool {
		var took bool
		taking, took = tries.firstHolding()
		return took
	}, func() string {
		return fmt.Sprintf("the standby never took the hold since the cut: its tries %v; %s", tries.all(), consumerState(publisher))
	})
	if !taking.delivering {
		t.Fatalf("the standby's try that took the hold, %s, ended without the durable bound to it, so the take-over waits for a later try: its tries %v; %s",
			taking, tries.all(), consumerState(publisher))
	}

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
	deliveries.Lock()
	delivered := firstDelivery.Sub(renewed)
	deliveries.Unlock()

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
	t.Logf("the durable's ack floor was %d (pull request %d); the standby fetched again pull requests %v above it and %v at or below it; its first delivery came %s and its first fetch came %s after the holder's last renewal; standby fetches %v; stream sequences %v; %s",
		floor, acknowledged, repeatsAbove, repeatsAtOrBelow, delivered.Round(time.Millisecond), took.Round(time.Millisecond), fetchesOf(standby, pullRequests(last)), sequences, consumerState(publisher))
	if len(repeatsAtOrBelow) > 0 {
		t.Errorf("the take-over delivered again pull requests %v, at or below the durable's ack floor %d", repeatsAtOrBelow, floor)
	}
	if bound := intakeHoldTTL + durableBindInterval; delivered > bound {
		t.Errorf("the standby's first delivery came %s after the cut-off holder's last renewal; want within intakeHoldTTL plus one durableBindInterval (%s)",
			delivered.Round(time.Millisecond), bound)
	}
}

// standbyTries is each try of a standby for its durable's hold and the durable under it, in the
// order the tries ended (heldDurable.run, onOwnTries).
type standbyTries struct {
	mu    sync.Mutex
	tries []standbyTry
}

// standbyTry is one try as it ended: its number from the standby's first, whether the standby then
// held the hold, and whether it delivered from the durable (intakeDelivers).
type standbyTry struct {
	number              int
	holding, delivering bool
}

func (s standbyTry) String() string {
	return fmt.Sprintf("try %d (holding %t, delivering %t)", s.number, s.holding, s.delivering)
}

// add notes a try that has ended. The standby's run loop calls it, from its attempted hook.
func (s *standbyTries) add(holding, delivering bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tries = append(s.tries, standbyTry{number: len(s.tries) + 1, holding: holding, delivering: delivering})
}

// firstHolding is the first try that ended with the standby holding the hold: the try that took it.
func (s *standbyTries) firstHolding() (standbyTry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, try := range s.tries {
		if try.holding {
			return try, true
		}
	}
	return standbyTry{}, false
}

// all is every try noted so far, for a failure message.
func (s *standbyTries) all() []standbyTry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]standbyTry(nil), s.tries...)
}
