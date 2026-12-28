package store

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// RawLeasePool is the lease pool's raw handle, whose transactions take no step of the shared pool.
type RawLeasePool struct{ pool *pgxpool.Pool }

func (p *RawLeasePool) Exec(ctx context.Context, sql string, args ...any) error {
	return p.pool.Exec(ctx, sql, args...)
}

func (p *RawLeasePool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	return p.pool.BeginTx(ctx, options)
}
