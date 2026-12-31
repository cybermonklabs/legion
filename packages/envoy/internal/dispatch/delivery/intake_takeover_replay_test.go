package delivery

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestATakeOverAfterAFirstDeliveryLeftUnsettledDeliversAtMostTheInFlightWindowAgain(t *testing.T) {
	t.Parallel()
	named := []envoybustest.ConnectOption{envoybustest.WithStoreReplies(testnatsstream.NotificationsStream, natslayout.SharedReplies)}
	for _, row := range []struct {
		name            string
		holder, standby []envoybustest.ConnectOption
		prefix          string
	}{
		{name: "from-the-release-before", standby: named, prefix: "_INBOX.notifications."},
		{name: "to-the-release-before", holder: named, prefix: "_INBOX."},
		{name: "within-this-release", holder: named, standby: named, prefix: "_INBOX.notifications."},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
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
			}, row.holder...)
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
				info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
				return err == nil && info.AckFloor.Stream == sequences[unsettled]-1 &&
					info.Delivered.Stream == sequences[last] && info.NumAckPending == 1
			}, func() string {
				return fmt.Sprintf("the row is not arranged: the holder must hold pull request %d unsettled and have handled 2 to %d, with the durable's ack floor at %d, its delivered sequence at %d and one message awaiting an ack; the holder fetched %v; %s",
					unsettled, last, sequences[unsettled]-1, sequences[last], fetchesOf(holder, pullRequests(last)), consumerState(publisher))
			})

			standby := startIntakeProcess(t, pool, natsURL, nil, row.standby...)
			stopped := make(chan struct{})
			go func() {
				holder.stop()
				close(stopped)
			}()
			stopDeadline := stopClock.Now().Add(tuningFor(t).stopBudget)
			stopClock.AwaitArmedAt(t, "the holder's stop deadline, armed as its Run's context ended", stopDeadline)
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
			after := last + 1
			publishMergedPullRequest(t, publisher, after)
			awaitReplayHandled(t, publisher, standby)
			handedBack := false
			for _, answer := range answersOnceAcknowledged(t, answers, after) {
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

			for number := 1; number <= after; number++ {
				if holder.fetches(number)+standby.fetches(number) == 0 {
					t.Errorf("no process handled pull request %d; %s", number, consumerState(publisher))
				}
			}
			if standby.fetches(after) != 1 || holder.fetches(after) != 0 {
				t.Errorf("the message after the take-over was handled %d times by the standby and %d times by the holder, want once and never", standby.fetches(after), holder.fetches(after))
			}
			info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
			if err != nil {
				t.Fatalf("read the durable that was taken over: %v", err)
			}
			if token, under := strings.CutPrefix(info.Config.DeliverSubject, row.prefix); !under || strings.Contains(token, ".") {
				t.Errorf("the durable delivers to %q, want one token under %s", info.Config.DeliverSubject, row.prefix)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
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
		info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return err == nil && info.AckFloor.Stream == sequences[acknowledged] &&
			info.Delivered.Stream == sequences[last] && info.NumAckPending == 1
	}, func() string {
		return fmt.Sprintf("the row is not arranged: the holder must have handled pull requests 1 to %d and hold %d unsettled, with the durable's ack floor at %d (pull request %d), its delivered sequence at %d and one message awaiting an ack; the holder fetched %v; %s",
			last, unsettled, sequences[acknowledged], acknowledged, sequences[last], fetchesOf(holder, pullRequests(last)), consumerState(publisher))
	})
	standby, lapse := startLapseStandby(t, pool, natsURL, lapseStandbyPoll,
		envoybustest.WithStoreReplies(testnatsstream.NotificationsStream, natslayout.SharedReplies))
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
		info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return err == nil && !info.PushBound
	}, func() string {
		return "the row is not arranged: the killed holder's closed connection is still push-bound: " + consumerState(publisher)
	})
	before, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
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
	after, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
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
	if !strings.HasPrefix(after.Config.DeliverSubject, "_INBOX.notifications.") || strings.HasPrefix(before.Config.DeliverSubject, "_INBOX.notifications.") {
		t.Errorf("the kept durable delivers to %q after %q, want it moved from the release before's address to one under _INBOX.notifications.", after.Config.DeliverSubject, before.Config.DeliverSubject)
	}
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

func awaitReplayHandled(t *testing.T, publisher *envoybustest.Client, standby *intakeProcess) {
	t.Helper()
	awaitEverythingAcknowledged(t, publisher)
	conn := standby.client.Connection()
	reconnects := conn.Stats().Reconnects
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

func pullRequests(last int) []int {
	numbers := make([]int, last)
	for i := range numbers {
		numbers[i] = i + 1
	}
	return numbers
}
