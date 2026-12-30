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

func (r *Reconcile) passTimeout() time.Duration {
	if r.PassTimeout > 0 {
		return r.PassTimeout
	}
	return r.tickInterval()
}

type passStart time.Time

func (s passStart) Now() time.Time { return time.Time(s) }

func (r *Reconcile) ciResultsUntil(start time.Time) time.Time {
	span, bounded := r.PassDeadline.Within(passStart(start), r.passTimeout()/CIResultsShare)
	if !bounded {
		return time.Time{}
	}
	return start.Add(span)
}

func (r *Reconcile) repairCIResults(ctx context.Context, start time.Time) {
	if r.ciResults == nil {
		return
	}
	r.ciResults.pass(githubrate.WithCaller(ctx, CIResultsRepairCaller), r.tickInterval(), r.ciResultsUntil(start))
}
