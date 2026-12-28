package delivery

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func ReadCheckRows(ctx context.Context, q store.Queryer, deployRepo string, from, to time.Time) (RunsWithJobs, error) {
	return listRunsWithEveryJobStartedIn(ctx, q, deployRepo, DeliveryRunKindPRChecks, "", "pull_request", from, to)
}
