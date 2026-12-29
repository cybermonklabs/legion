package redeliver_test

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/redeliver"
)

//nolint:paralleltest // its rows write the package variable jittered (redeliver.FixJitter), which every sweep loop draws its waits from.
func TestTheSweepWaitsAtMostTwoMinutesBetweenSweeps(t *testing.T) {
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
				redeliver.FixJitter(t, tc.draw)
			}
			synctest.Test(t, func(t *testing.T) {
				var mu sync.Mutex
				var dues []time.Time
				gate := func(_ context.Context, _ *slog.Logger, _ duty.Leases, _ string, due time.Time, _ time.Duration, _ func(context.Context)) bool {
					mu.Lock()
					defer mu.Unlock()
					dues = append(dues, due)
					return true
				}
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan struct{})
				go func() {
					defer close(done)
					(&redeliver.Sweeper{}).RunUnderLease(ctx, redeliver.Interval, gate)
				}()
				synctest.Sleep(20 * redeliver.Interval)
				cancel()
				synctest.Wait()
				select {
				case <-done:
				default:
					t.Fatal("RunUnderLease did not return after cancellation")
				}

				mu.Lock()
				defer mu.Unlock()
				if len(dues) < 10 {
					t.Fatalf("sweeps due in twenty intervals = %d, want at least 10", len(dues))
				}
				var longest time.Duration
				late := 0
				for i := 1; i < len(dues); i++ {
					gap := dues[i].Sub(dues[i-1])
					longest = max(longest, gap)
					if gap > redeliver.Interval {
						late++
					}
				}
				t.Logf("stated wait %v; sweeps due %d; waits longer than stated %d of %d; longest wait %v",
					redeliver.Interval, len(dues), late, len(dues)-1, longest)
				if late > 0 {
					t.Errorf("%d of %d waits between sweeps were longer than the stated %v, the longest %v",
						late, len(dues)-1, redeliver.Interval, longest)
				}
			})
		})
	}
}
