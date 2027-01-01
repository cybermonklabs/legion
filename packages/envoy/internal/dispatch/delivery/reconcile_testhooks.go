//go:build testhooks

package delivery

import (
	"cmp"
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
)

type reconcileHooks struct{ ciRepairLimit time.Duration }

func (h reconcileHooks) afterRepairLimit(limit time.Duration) time.Duration {
	return cmp.Or(h.ciRepairLimit, limit)
}

// SetCIRepairLimit ends each CI repair step limit after it starts; zero keeps the tick interval.
func (r *Reconcile) SetCIRepairLimit(limit time.Duration) { r.testHooks.ciRepairLimit = limit }

// RunFirstPass runs one leased pass at once, for an end-to-end test that must see a pass inside its
// window (DISPATCH_TEST_RECONCILE_AT_START). The pass takes the lease for the period its start falls
// in, as any tick's does: a bucket of duty.LeasePeriod of the tick interval, aligned to the epoch.
// The first jittered tick of a Run after it comes within one tick interval of the start, so it can
// land in that bucket and find it served.
func (r *Reconcile) RunFirstPass(ctx context.Context, leases duty.Leases) {
	if !r.idle() {
		r.leasedPass(ctx, leases, r.clock.Now())
	}
}

// PassAtStart is a built Reconcile whose Run runs one pass as it starts, before its jittered ticks.
type PassAtStart struct{ reconcile *Reconcile }

// FirstPassAtStart ends the Reconcile's building: its answer has only Run.
func (r *Reconcile) FirstPassAtStart() PassAtStart { return PassAtStart{r} }

// Run is the Reconcile's RunFirstPass and then its Run.
func (p PassAtStart) Run(ctx context.Context, leases duty.Leases) {
	p.reconcile.RunFirstPass(ctx, leases)
	p.reconcile.Run(ctx, leases)
}
