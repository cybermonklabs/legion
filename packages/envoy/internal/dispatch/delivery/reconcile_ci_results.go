package delivery

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/githubrate"
)

const CIResultsRepairCaller = "ci_results_repair"

const CIResultsShare = 5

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

func (r *Reconcile) repairCIResults(ctx context.Context, start time.Time) {
	if r.ciResults == nil {
		return
	}
	r.ciResults.pass(githubrate.WithCaller(ctx, CIResultsRepairCaller), r.tickInterval(), r.ciResultsUntil(start))
}
