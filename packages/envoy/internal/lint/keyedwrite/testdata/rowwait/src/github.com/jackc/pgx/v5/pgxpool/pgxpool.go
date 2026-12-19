// Package pgxpool stands in for pgx's pool: a connection it hands out sends statements and
// batches.
package pgxpool

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Conn is one connection the pool hands out.
type Conn struct{}

func (*Conn) Exec(ctx context.Context, sql string, args ...any) error          { return nil }
func (*Conn) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults { return nil }
