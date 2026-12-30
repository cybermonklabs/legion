//go:build testhooks

package delivery

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// PassAtStart is a Reconcile whose Run runs one pass as it starts, before its jittered ticks.
type PassAtStart struct{ *Reconcile }

// FirstPassAtStart is for an end-to-end test that must see a pass inside its window
// (DISPATCH_TEST_RECONCILE_AT_START). The pass takes the lease for the period its start falls in,
// as any tick's does: a bucket of duty.LeasePeriod of the tick interval, aligned to the epoch. The
// first jittered tick comes within one tick interval of the start, so it can land in that bucket
// and find it served.
func (r *Reconcile) FirstPassAtStart() PassAtStart { return PassAtStart{r} }

// Run runs the first pass and then the Reconcile's own Run.
func (p PassAtStart) Run(ctx context.Context, leases duty.Leases) {
	if p.HasApp() {
		p.leasedPass(ctx, leases, p.clock.Now())
	}
	p.Reconcile.Run(ctx, leases)
}
