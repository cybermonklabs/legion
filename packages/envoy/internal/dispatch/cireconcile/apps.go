package cireconcile

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

const AppCheckInterval = delivery.AppCheckInterval

func (r *Reconciler) checkApp(ctx context.Context) {
	delivery.CheckProjectAppCoverage(ctx, r.clock(), r.Pool, r.GitHub, r.Logger, "ci reconcile")
}
