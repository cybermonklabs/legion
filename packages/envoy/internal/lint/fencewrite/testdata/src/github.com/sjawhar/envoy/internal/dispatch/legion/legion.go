// Package legion stands in for the Legion fence: the step a daemon's write's transactions take.
package legion

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TransactionStep is the step the fence's check makes for a daemon's write.
func TransactionStep(project string) store.BeforeCommit {
	return func(ctx context.Context, tx pgx.Tx) error { return tx.Exec(ctx, "select 1") }
}
