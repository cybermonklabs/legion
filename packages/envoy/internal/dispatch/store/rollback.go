package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// RollbackOnItsOwnContext rolls tx back even when ctx has ended. The two-second
// bound prevents a stalled database from holding the caller indefinitely. Values
// in ctx remain available to the rollback.
func RollbackOnItsOwnContext(ctx context.Context, tx pgx.Tx) {
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_ = tx.Rollback(rollback)
}
