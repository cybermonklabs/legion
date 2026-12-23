package delivery

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

// WithCIRepair makes each pass run step, the CI repair (cievents.RepairStep), after the head pass,
// the prune of applied deliveries and the close pass, and before the settings gate, so neither a
// missing delivery setting nor a failed delivery step skips it. Without it a pass runs no repair.
func (r *Reconcile) WithCIRepair(step *cievents.RepairStep) *Reconcile {
	r.ciRepair = step
	return r
}

// runCIRepair runs the CI repair step, bounded by the pass's interval, on ctx: the pass's context
// before its GitHub-read attempt begins, so a repair read GitHub refuses is the repair's own,
// counted under its own caller kind, and never a failed read of the delivery reconcile.
func (r *Reconcile) runCIRepair(ctx context.Context) {
	if r.ciRepair == nil {
		return
	}
	r.ciRepair.Run(ctx, time.Now().Add(r.tickInterval()))
}
