package delivery

import (
	"cmp"
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

// WithCIRepair makes each pass run step, the CI repair (cievents.RepairStep), after the head pass,
// the prune of applied deliveries and the close pass, whether or not one of them failed. Without it
// a pass runs no repair. A step ends one tick interval after it starts, or after limit where a test process gives one.
func (r *Reconcile) WithCIRepair(step *cievents.RepairStep, limit time.Duration) *Reconcile {
	r.ciRepair, r.ciRepairLimit = step, limit
	return r
}

func (r *Reconcile) runCIRepair(ctx context.Context) {
	if r.ciRepair == nil {
		return
	}
	r.ciRepair.Run(ctx, time.Now().Add(cmp.Or(r.ciRepairLimit, r.tickInterval())))
}
