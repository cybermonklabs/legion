package duty_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/architecture"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
)

//nolint:paralleltest // its rows fix duty.JitterN (fixJitter), the package variable every jittered wait reads.
func TestTheFiveMinuteReadsWaitAtMostFiveMinutesBetweenPasses(t *testing.T) {
	for _, loop := range []struct {
		name     string
		interval time.Duration
	}{
		{"architecture_import", architecture.SyncInterval},
		{"delivery_reconcile", delivery.ReconcileInterval},
	} {
		t.Run(loop.name, func(t *testing.T) {
			for _, tc := range []struct {
				name string
				draw func(n time.Duration) time.Duration
			}{
				{"control_no_jitter", func(time.Duration) time.Duration { return 0 }},
				{"the_loops_own_draw", nil},
				{"largest_draw", func(n time.Duration) time.Duration { return n - 1 }},
			} {
				t.Run(tc.name, func(t *testing.T) {
					if tc.draw != nil {
						fixJitter(t, tc.draw)
					}
					synctest.Test(t, func(t *testing.T) {
						var passes passClock
						ctx, cancel := context.WithCancel(context.Background())
						done := make(chan struct{})
						go func() {
							defer close(done)
							duty.RunJittered(ctx, loop.interval, func() bool { return false }, func(context.Context, time.Time) { passes.record() })
						}()
						synctest.Sleep(20 * loop.interval)
						cancel()
						synctest.Wait()
						select {
						case <-done:
						default:
							t.Fatal("RunJittered had not returned once its context ended")
						}

						at := passes.times()
						if len(at) < 10 {
							t.Fatalf("passes in twenty intervals = %d, want at least 10", len(at))
						}
						var longest time.Duration
						late := 0
						for i := 1; i < len(at); i++ {
							gap := at[i].Sub(at[i-1])
							longest = max(longest, gap)
							if gap > loop.interval {
								late++
							}
						}
						t.Logf("%s: stated wait %v; passes %d; waits longer than stated %d of %d; longest wait %v",
							loop.name, loop.interval, len(at), late, len(at)-1, longest)
						if late > 0 {
							t.Errorf("%d of %d waits between %s passes were longer than the stated %v, the longest %v",
								late, len(at)-1, loop.name, loop.interval, longest)
						}
					})
				})
			}
		})
	}
}
