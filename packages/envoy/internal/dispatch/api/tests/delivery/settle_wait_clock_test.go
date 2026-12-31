//go:build testhooks

package delivery_test

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestTheSettleWaitNeverSetsAHeldClockBehindWhatItsTimerSaw: a Held fake's Now runs on with the
// wall clock while a timer's function runs, as a settlement's render and write take wall time. Once
// the wait has fired that timer, the fake reads no earlier than the moment the function saw, for a
// deadline still ahead and for one already passed: a stamp the settlement took is never later than
// the document service's clock after the wait.
func TestTheSettleWaitNeverSetsAHeldClockBehindWhatItsTimerSaw(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		delay   time.Duration
		overdue bool
	}{
		{name: "a deadline ahead", delay: time.Second},
		{name: "a deadline passed", delay: 20 * time.Millisecond, overdue: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			// A bubble (testing/synctest) runs the held fake on the bubble's clock, so the timer's
			// function takes its wall time without the test spending it: synctest.Sleep spends it
			// on that clock alone.
			testwait.Bubble(t, func(t testing.TB) {
				fake := clocktest.Held()
				seen := make(chan time.Time, 1)
				fake.AfterFunc(row.delay, func() {
					synctest.Sleep(250 * time.Millisecond)
					seen <- fake.Now()
				})
				if row.overdue {
					deadline := fake.Armed()[0]
					testwait.Until(t, "the held clock to pass the armed deadline by another timer delay", func() (time.Time, bool) {
						now := fake.Now()
						return now, now.After(deadline.Add(row.delay))
					})
				}
				apitest.AwaitSettledOn(t, "the timer to fire", func() (bool, bool) { return true, true }, fake)
				inside := testwait.Receive(t, "the timer's function to report the moment it saw", seen)
				if after := fake.Now(); after.Before(inside) {
					t.Errorf("after the wait the held clock reads %s, %v behind the %s its timer's function saw",
						after.Format(time.RFC3339Nano), inside.Sub(after), inside.Format(time.RFC3339Nano))
				}
			})
		})
	}
}
