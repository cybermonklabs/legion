// Package store stands in for the store: its Pool is the shared pool, whose statement methods
// keyedwrite.Stops names.
package store

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Pool is the shared pool.
type Pool struct{ pool *pgxpool.Pool }

func (p *Pool) Exec(ctx context.Context, sql string, args ...any) error {
	return p.pool.Exec(ctx, sql, args...)
}

func (p *Pool) Query(ctx context.Context, sql string, args ...any) error {
	return p.pool.Query(ctx, sql, args...)
}

func (p *Pool) QueryRow(ctx context.Context, sql string, args ...any) error {
	return p.pool.QueryRow(ctx, sql, args...)
}

func (p *Pool) query(ctx context.Context, owner bool, sql string, args []any) error {
	if owner {
		return p.startViewed(ctx, sql, args)
	}
	return p.pool.Query(ctx, sql, args...)
}

func (p *Pool) queryRow(ctx context.Context, owner bool, sql string, args []any) error {
	if owner {
		return p.startViewed(ctx, sql, args)
	}
	return p.pool.QueryRow(ctx, sql, args...)
}

func (p *Pool) SendBatch(ctx context.Context, batch any) error { return p.pool.SendBatch(ctx, batch) }

func (p *Pool) CopyFrom(ctx context.Context, table string) error { return p.pool.CopyFrom(ctx, table) }

func (p *Pool) Begin(ctx context.Context) error { return p.begin(ctx, pgxpool.TxOptions{}) }

func (p *Pool) BeginTx(ctx context.Context, options pgxpool.TxOptions) error {
	return p.begin(ctx, options)
}

func (p *Pool) begin(ctx context.Context, options pgxpool.TxOptions) error {
	return p.pool.BeginTx(ctx, options)
}
