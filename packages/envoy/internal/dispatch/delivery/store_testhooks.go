//go:build testhooks

package delivery

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func UpsertPullRequest(ctx context.Context, pool *store.Pool, pr DeliveryPullRequest) error {
	return appliedOnce(ctx, pool, effectPullRequest, func(q dbWriter) error {
		return upsertPullRequestRow(ctx, q, pr, false, nil)
	})
}
