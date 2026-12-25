package delivery

import (
	"context"
	"time"
)

// CIRepair is the CI repair a pass runs (cievents.RepairStep), which ends its work at deadline.
type CIRepair interface {
	Run(ctx context.Context, deadline time.Time)
}

// WithCIRepair makes each pass run step, the CI repair (cievents.RepairStep), after the head pass,
// the prune of applied deliveries and the close pass, and before the settings gate, so neither a
// missing delivery setting nor a failed delivery step skips it. Its deadline is the pass's bound
// (PassTimeout) after it starts. Without it a pass runs no repair.
func (r *Reconcile) WithCIRepair(step CIRepair) *Reconcile {
	r.ciRepair = step
	return r
}

func (r *Reconcile) runCIRepair(ctx context.Context) {
	if r.ciRepair == nil {
		return
	}
	r.ciRepair.Run(ctx, time.Now().Add(r.passTimeout()))
}
