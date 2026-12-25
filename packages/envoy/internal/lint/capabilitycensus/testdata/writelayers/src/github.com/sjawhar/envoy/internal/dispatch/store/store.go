// Package store ends the read-only transaction a read at a cut opens of its own, which only a
// context that carries a cut makes.
package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// endRead rolls back tx, the read-only transaction a read at a cut opened.
func endRead(ctx context.Context, tx pgx.Tx) {
	_ = tx.Rollback(ctx)
}

// EndRead ends tx (endRead).
func EndRead(ctx context.Context, tx pgx.Tx) {
	endRead(ctx, tx)
}
