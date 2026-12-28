// Package other is outside the Dispatch server, which the rule does not read.
package other

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// HoldALock takes a lock outside the server.
func HoldALock(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, store.OwnerLockStatement("1")) // allowed: a package outside the scope roots is outside the rule
	return err
}
