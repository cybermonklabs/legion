package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// ExecLockWait runs a lock's statement, as the store's does past the role's default timeout.
func ExecLockWait(ctx context.Context, tx pgx.Tx, sql string, args ...any) error {
	return tx.Exec(ctx, sql, args...)
}
