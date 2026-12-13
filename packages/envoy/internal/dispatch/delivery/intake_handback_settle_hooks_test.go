//go:build testhooks

package delivery

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A hand-back still pending when the holder's hold is lost never reaches the durable a standby
// recreates.
//
// A stop whose hand-back is pending at its deadline returns with the hold renewing on a goroutine of
// its own until that hand-back lands (heldDurable.finalizeHandBacks). A hold whose renewals then
// fail, as when the database is out of reach, is lost intakeHoldMargin before its row lapses, and
// the standby takes the durable over once it has. The hand-back, waiting behind a write that holds
// nats.go's lock, would go out once that write ends, onto the standby's consumer; so the lost hold
// severs the connection that carries it, which ends the write and drops the hand-back
// (heldDurable.severHandBacks, bus.Client.Sever).
//
// Both subtests hold a write on the holder's link from inside its stop's hand-back
// (stopWithAHeldHandBack), move the holder's stop clock to the stop's deadline (passStop), and
// require the stop returned with the hand-back pending and the hold live. Two subtests:
//   - a hand-back pending while the hold renews (the control): the row moves the hold's clock to
//     its next renewal and reads it land (renewHoldOnItsClock), the link moves, the holder releases
//     its hold, and the hand-back reaches the server before the standby creates the durable.
//   - a hand-back pending when the hold's renewals fail: the row refuses the holder's every database
//     statement (cuttableLeases), moves the hold's clock to the loss deadline and past the wait the
//     loss watcher arms for a flush's answer there, until the sever has reset the holder's sockets
//     (loseHoldUntilSevered, with bus.AfterSeverResetForTest), and requires the holder logged the
//     sever's line. The reset is the one fact of the sever the row can read: the row holds nats.go's
//     connection lock itself (HandshakeHold.HoldWriteLock), so the close that follows the reset waits
//     for that lock and no state of the connection can be read, and the line comes before the sever
//     begins (heldDurable.severHandBacks), so a row that went on at the line could lapse the hold's
//     row, have the standby recreate the durable and let the link move before the reset, and the
//     hand-back would go out on a socket nothing had reset yet. Only once the reset has come does the
//     row lapse the hold's row on the database's clock (lapseHoldRow), so the standby takes the
//     durable over. Once the standby has created it, the row lets the link move. It then waits until
//     the hand-back's publish has returned, flushes the holder's connection unless it has closed, so
//     the server has handled whatever that connection sent, and takes a barrier of its watch
//     (durableEvents.barrier), so the watch has recorded it. No -NAK reached the server after the
//     creation; a hand-back dropped with the severed connection never reaches it, which is allowed
//     (requireNoHandBackAfterCreation). The standby acknowledges the message as soon as it is
//     delivered, so a late -NAK usually finds it acknowledged and changes no count; the order is what
//     shows it.
//
// Each ends by requiring that the standby's consumer delivered each message the holder left once.
// No step waits on a time: the stop's deadline, the hold's renewal and loss deadline, the loss
// watcher's wait and the flushes' bounds are on the holder's two fake clocks, the hold's row lapses
// by the row's own statement, and the standby tries for the hold only where the row moves its own
// fake; every wait is testwait's, which only guards against an event that never comes. The negative
// control is the finalizer before the sever, which returned at the lost hold and left the hand-back
// pending: the second subtest fails there, since no sever comes and the wait for its reset gives up.
// A sever whose line is logged well before its reset (a sleep between the two) fails the row as it
// was, which went on at the line, with a -NAK after the creation, and passes this one.
func TestAHandBackPendingWhenTheHoldIsLostNeverReachesTheStandbysDurable(t *testing.T) {
	// Not parallel: the second subtest reads the process's sever hook (bus.AfterSeverResetForTest),
	// which every Sever in the test binary calls, so the row runs in the serial phase, where no
	// other test runs to sever while it reads the hook. Its two subtests run beside each other: the
	// first severs nothing, its hold being released with its hand-back confirmed.
	for _, tc := range []struct {
		name string
		lose bool
	}{
		{name: "a hand-back pending while the hold renews"},
		{name: "a hand-back pending when the hold's renewals fail", lose: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logs := captureIntakeLogs(t)
			row := stopWithAHeldHandBack(t)
			row.passStop(t)
			if !row.handBackPending() {
				t.Fatal("control: the stop's hand-back reached NATS while the write was held")
			}
			if !holdLive(t, row.pool, row.holder.intake.holder) {
				t.Fatal("control: the stop released its hold with its hand-back pending")
			}
			if !tc.lose {
				row.renewHoldOnItsClock(t)
				row.thaw()
				row.standbyTakesOverOnceReleased(t)
				requireHandBackBeforeCreation(t, row.recorded, row.from, row.publisher, row.sequences)
				return
			}
			// The hook marks the first sever from here on, which no other test makes (the row is
			// serial) and the first subtest does not make: the holder's.
			reset := make(chan struct{})
			var resetOnce sync.Once
			t.Cleanup(bus.AfterSeverResetForTest(func() { resetOnce.Do(func() { close(reset) }) }))
			row.holder.leases.cut.Store(true)
			loseHoldUntilSevered(t, row.holdClock, row.holder.intake,
				"the lost hold's sever to reset the sockets of the connection that carries the pending hand-back (a finalizer that returns at the loss severs nothing)",
				func() (string, bool) {
					select {
					case <-reset:
						return "a sever has reset the holder's sockets", true
					default:
						return fmt.Sprintf("no sever has reset the holder's sockets; the holder logged %q", loggedMessages(logs())), false
					}
				})
			if !loggedMessage(logs(), intakeHandBacksSevered) {
				t.Fatalf("a sever reset the holder's sockets, and the holder did not log the sever's line %q: it logged %q", intakeHandBacksSevered, loggedMessages(logs()))
			}
			lapseHoldRow(t, row.pool, row.holder.intake.holder)
			row.standby.untilDelivering(t, "the standby to take over the hold the holder lost")
			row.recorded.waitFor(t, func() bool { return slices.Contains(row.recorded.since(row.from), durableCreated) }, func() string {
				return fmt.Sprintf("the standby did not take over the lapsed hold and create the durable: %q; %s", row.recorded.since(row.from), consumerState(row.publisher))
			})
			row.thaw()
			testwait.Receive(t, "the hand-back's publish to return once the link moved", row.delivery.handBacksLanded())
			if err := row.conn.FlushWithContext(testnats.Context(t)); err != nil && !errors.Is(err, natsgo.ErrConnectionClosed) {
				t.Fatalf("flush the holder's connection once its link moved: %v", err)
			}
			row.recorded.barrier(t)
			requireNoHandBackAfterCreation(t, row.recorded, row.from, row.publisher, row.sequences)
		})
	}
}
