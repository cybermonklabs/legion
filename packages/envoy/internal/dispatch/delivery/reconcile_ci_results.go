package delivery

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/githubrate"
)

// CIResultsRepairCaller is the caller kind of every call to GitHub the CI-results repair makes
// (githubrate.WithCaller), which the rate reading counts the process's own calls by: its listings,
// its reads of runs and its check of the App's installations.
const CIResultsRepairCaller = "ci_results_repair"

// CIResultsShare is how much of a pass's bound (Reconcile.PassTimeout) the CI-results repair may
// spend, one part in CIResultsShare from the pass's start: a minute of a 5-minute pass. A
// process's first passes sweep CIResultsSweepReach of runs, and the steps after the repair read
// GitHub on the same budget, so the repair's runs past its share are the next pass's.
const CIResultsShare = 5

// WithCIResults sets the CI-results repair step, which each pass runs after its close step and
// before it reads the delivery settings, so it runs whether or not delivery is configured. A nil
// repair leaves the step off.
func (r *Reconcile) WithCIResults(repair *CIResultsRepair) *Reconcile {
	r.ciResults = repair
	return r
}

// passTimeout is one pass's bound: PassTimeout, else the interval the loop ticks on.
func (r *Reconcile) passTimeout() time.Duration {
	if r.PassTimeout > 0 {
		return r.PassTimeout
	}
	return r.tickInterval()
}

// ciResultsUntil is where the CI-results repair's share of the pass that began at start ends, on
// the pass's clock: CIResultsShare's part of passTimeout after start, or a test's PassDeadline in
// its place, and the zero time for a PassDeadline of no end. The repair arms it on its own deadline
// clock, which in a deployment is the pass's, clock.Real.
func (r *Reconcile) ciResultsUntil(start time.Time) time.Time {
	if r.PassDeadline.IsZero() {
		return start.Add(r.passTimeout() / CIResultsShare)
	}
	span, bounded := r.PassDeadline.Within(r.clock, 0)
	if !bounded {
		return time.Time{}
	}
	return r.clock.Now().Add(span)
}

// repairCIResults runs one pass of the CI-results repair, where one is set, within its share of
// the pass that began at start (ciResultsUntil), its calls to GitHub counted under
// CIResultsRepairCaller.
func (r *Reconcile) repairCIResults(ctx context.Context, start time.Time) {
	if r.ciResults == nil {
		return
	}
	r.ciResults.pass(githubrate.WithCaller(ctx, CIResultsRepairCaller), r.tickInterval(), r.ciResultsUntil(start))
}
