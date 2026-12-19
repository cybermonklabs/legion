package delivery

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A durable lost while its holder cannot write the start into the hold's token -- the database
// out of the holder's reach, so the write fails and the hold is lost with it -- is created again by
// the next holder at the ack floor the holder's renewals carried into the hold's row, and not after
// the stream's last message. Created there, as a durable with no start recorded is, it would never
// deliver the messages published from the floor to that end.
//
// The holder handles and acknowledges two pull requests, and a check of its durable reads the ack
// floor after them. The hold renews on the holder's hold clock (heldDurable.holdClock), a fake the
// row moves, whose renewals tick at intakeHoldRenew, as its checks do: the renewal of the first
// tick can read the mark before the first check sets it, so the row moves the clock to the second
// tick, armed only once the first check has returned, and waits until the hold's row records the
// sequence after the floor as its mark (duty.HoldMark), which the second tick's renewal carries.
// The holder then acknowledges two more, which no check reads: the replay delivers those again,
// and they are the duplicate window the row measures. The test then cuts the holder off from
// Postgres (cuttableLeases), deletes the durable, publishes two more pull requests, and moves the
// hold clock to the check that finds the durable gone: its write of the start fails. Until the cut
// the hold's row lasts a day on the database's clock (dayLongHoldRows), so the renewals land
// however much wall time a loaded machine puts between the moves; after the durable's loss the test
// lapses the row on the database's clock (lapseHoldRow), as the TTL passing with no renewal does. A
// second intake, started then as a process of its own, takes the hold and creates the durable
// again. It must start at the floor, so the two published after the loss get their head rows.
func TestADurableLostWhileItsHolderCannotRecordTheStartIsCreatedAgainAtTheFloorItsRenewalsCarried(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	key := seedHeadIssue(t, ctx, pool, 62)
	publisher := intakeTestClient(t)
	checks := make(chan struct{}, 1)
	checked := func() {
		select {
		case checks <- struct{}{}:
		default:
		}
	}
	tuningFor(t).checked.Store(&checked)

	holderLeases := &cuttableLeases{pool: dayLongHoldRows{deliveryTestLeases(t, pool)}}
	holdClock := fakeIntakeClock()
	start := holdClock.Now()
	holder := newIntake(tuningFor(t), intakeTestClient(t), pool, holderLeases, newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	holder.holdClock = holdClock
	startIntake(t, holder)
	bound := awaitPushBound(t, publisher, "", "the holder never bound its durable")
	// moveToCheck moves the holder's hold clock to its check n of its durable, once the run loop has
	// armed it (clock.Ticker arms a tick once the work for the one before has returned).
	moveToCheck := func(n int) {
		t.Helper()
		holdClock.AwaitArmedAt(t, fmt.Sprintf("the holder's check %d of its durable", n), start.Add(time.Duration(n)*intakeHoldRenew))
		holdClock.Set(start.Add(time.Duration(n) * intakeHoldRenew))
	}

	const firstBefore, secondBefore, firstUnread, secondUnread, firstAfter, secondAfter = 6201, 6202, 6203, 6204, 6205, 6206
	publishPullRequestEnvelope(t, publisher, "acme", "widgets", firstBefore, openedForKey(firstBefore, key, "6201620162016201620162016201620162016201"))
	floor := publishPullRequestEnvelope(t, publisher, "acme", "widgets", secondBefore, openedForKey(secondBefore, key, "6202620262026202620262026202620262026202"))
	awaitAcknowledged(t, publisher)
	moveToCheck(1)
	testwait.Receive(t, "the holder's check that reads the ack floor at the second pull request", checks)
	moveToCheck(2)
	testwait.Until(t, "a renewal after the check that read the floor to carry the sequence after it into the hold's row", func() (string, bool) {
		mark, err := duty.HoldMark(ctx, pool, intakeHoldName(bus.DispatchDeliveryDurable))
		return fmt.Sprintf("mark %d, error %v", mark, err), err == nil && mark == int64(floor+1)
	})

	firstUnreadSeq := publishPullRequestEnvelope(t, publisher, "acme", "widgets", firstUnread, openedForKey(firstUnread, key, "6203620362036203620362036203620362036203"))
	lastUnread := publishPullRequestEnvelope(t, publisher, "acme", "widgets", secondUnread, openedForKey(secondUnread, key, "6204620462046204620462046204620462046204"))
	awaitAcknowledged(t, publisher)

	holderLeases.cut.Store(true)
	if err := publisher.JS().DeleteConsumer(bus.Stream, bus.DispatchDeliveryDurable); err != nil {
		t.Fatalf("delete the delivery durable: %v", err)
	}
	firstAfterSeq := publishPullRequestEnvelope(t, publisher, "acme", "widgets", firstAfter, openedForKey(firstAfter, key, "6205620562056205620562056205620562056205"))
	publishPullRequestEnvelope(t, publisher, "acme", "widgets", secondAfter, openedForKey(secondAfter, key, "6206620662066206620662066206620662066206"))
	moveToCheck(3)
	waitFor(t, func() bool {
		for _, record := range logs() {
			if record["level"] == "ERROR" && record["msg"] == durableLost && record["name"] == bus.DispatchDeliveryDurable {
				return true
			}
		}
		return false
	}, func() string {
		return fmt.Sprintf("the holder's check of its deleted durable did not say at ERROR that it was lost: %v", logs())
	})
	lapseHoldRow(t, pool, holder.holder)

	second := storetest.SecondProcess(t, &store.Store{Pool: pool})
	standby := newIntake(tuningFor(t), intakeTestClient(t), second.Pool, deliveryTestLeases(t, second.Pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, second.Pool), NewAttributor())
	startIntake(t, standby)
	created := awaitPushBound(t, publisher, bound.Config.DeliverSubject, "the standby never created the lost durable again")
	if created.Config.OptStartSeq != floor+1 {
		t.Fatalf("the standby created the lost durable again at stream sequence %d, want %d, the sequence after the ack floor the holder's renewals carried; "+
			"the messages from %d, the first published after the loss, to %d were never delivered\n%s",
			created.Config.OptStartSeq, floor+1, firstAfterSeq, created.Config.OptStartSeq-1, intakeStateReport(t, publisher))
	}
	for _, number := range []int{firstAfter, secondAfter, firstUnread, secondUnread} {
		waitFor(t, func() bool { return headRows(t, ctx, pool, number) == 1 }, func() string {
			return fmt.Sprintf("%s#%d has %d head rows after the standby created the durable again at %d, want 1\n%s",
				deliveryRepo, number, headRows(t, ctx, pool, number), created.Config.OptStartSeq, intakeStateReport(t, publisher))
		})
	}
	t.Logf("the standby replayed from %d: the %d messages the holder acknowledged after the floor its last renewal carried (%d to %d) are delivered again",
		created.Config.OptStartSeq, lastUnread-firstUnreadSeq+1, firstUnreadSeq, lastUnread)
}
