//go:build testhooks

package goingrun

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReleaseClaim returns an unhanded run to the queue only under the exact live lease Claim made.
// It leaves the saved steps, budget and crash count alone.
func ReleaseClaim(ctx context.Context, pool *store.Pool, id, token string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockLease(ctx, tx, id, token); err != nil {
		return err
	}
	if err := requeueRuns(ctx, tx, []string{id}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
