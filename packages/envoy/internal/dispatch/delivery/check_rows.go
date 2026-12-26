package delivery

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ReadCheckRows(ctx context.Context, q store.Queryer, deployRepo string, from, to time.Time) (deliverydata.RunsWithJobs, error) {
	return listRunsWithEveryJobStartedIn(ctx, q, deployRepo, deliverydata.DeliveryRunKindPRChecks, "", "pull_request", from, to)
}
