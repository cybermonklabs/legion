//go:build testhooks

package delivery

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // the second subtest reads the process's sever hook (bus.AfterSeverResetForTest), which every Sever in the test binary calls, so the row runs in the serial phase, where no other test runs to sever while it reads the hook. Its two subtests run beside each other: the first severs nothing, its hold being released with its hand-back confirmed.
func TestAHandBackPendingWhenTheHoldIsLostNeverReachesTheStandbysDurable(t *testing.T) {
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
			reset := make(chan struct{})
			var resetOnce sync.Once
			t.Cleanup(envoybustest.AfterSeverResetForTest(func() { resetOnce.Do(func() { close(reset) }) }))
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
