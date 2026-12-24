package delivery

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

func (r *Reconcile) WithCIRepair(step *cievents.RepairStep) *Reconcile {
	r.ciRepair = step
	return r
}

func (r *Reconcile) runCIRepair(ctx context.Context) {
	if r.ciRepair == nil {
		return
	}
	r.ciRepair.Run(ctx, time.Now().Add(r.tickInterval()))
}
