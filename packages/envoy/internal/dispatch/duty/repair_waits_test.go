package duty_test

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

var ciRepairGuide = filepath.Join("..", "..", "..", "..", "..", "docs", "site", "src", "content", "docs", "dispatch", "server", "ci-repair.md")

// probeBounds are the phrasings the CI repair guide states its hourly bound of quota probes in.
var probeBounds = []*regexp.Regexp{
	regexp.MustCompile(`at most (\d+) times an hour`),
	regexp.MustCompile(`up to (\d+) logical probes per installation in a rolling hour`),
}

// The CI repair guide's bound on the quota probes (GET /rate_limit) a running reconcile sends an
// installation in an hour is the most passes a rolling hour can hold: the reconcile waits at least
// duty.LeasePeriod of its interval after a pass, the least JitteredWithin draws, so passes start at
// least 4m30s apart and an hour holds 14, at most one probe in each. Each bound the guide states,
// in either phrasing, is 14, and it states at least one. The control: the guide's earlier sentence,
// which counted 5-minute waits, states 12.
func TestTheStatedProbeBoundIsTheMostPassesAnHourCanHold(t *testing.T) {
	t.Parallel()
	guide, err := os.ReadFile(ciRepairGuide)
	if err != nil {
		t.Fatalf("read the CI repair guide: %v", err)
	}
	period := duty.LeasePeriod(delivery.ReconcileInterval)
	want := int(time.Hour/period) + 1
	stated := 0
	for _, phrasing := range probeBounds {
		for _, bound := range phrasing.FindAllSubmatch(guide, -1) {
			stated++
			if n, err := strconv.Atoi(string(bound[1])); err != nil || n != want {
				t.Errorf("the guide states %d probes an hour (%q), want %d: passes start at least %v apart, so a rolling hour"+
					" holds %d", n, bound[0], want, period, want)
			}
		}
	}
	if stated == 0 {
		t.Errorf("the guide states no hourly bound of quota probes, want %d: passes start at least %v apart, so a rolling"+
			" hour holds %d", want, period, want)
	}
}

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
