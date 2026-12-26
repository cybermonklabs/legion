// Package store stands in for the store: its Pool is the shared pool, whose statement methods
// keyedwrite.PoolStops names, and a context carries the Legion fence's step its transactions take.
package store

import (
	"context"

	"github.com/jackc/pgx/v5"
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

func (p *Pool) SendBatch(ctx context.Context, batch any) error { return p.pool.SendBatch(ctx, batch) }

func (p *Pool) CopyFrom(ctx context.Context, table string) error { return p.pool.CopyFrom(ctx, table) }

func (p *Pool) Begin(ctx context.Context) (pgx.Tx, error) { return p.begin(ctx, pgx.TxOptions{}) }

func (p *Pool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	return p.begin(ctx, options)
}

func (p *Pool) begin(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	return p.pool.BeginTx(ctx, options)
}

// BeforeCommit is a step a transaction takes before its COMMIT.
type BeforeCommit func(ctx context.Context, tx pgx.Tx) error

type fenceStepKey struct{}

// WithFenceStep returns ctx carrying the Legion fence's step.
func WithFenceStep(ctx context.Context, step BeforeCommit) context.Context {
	return context.WithValue(ctx, fenceStepKey{}, step)
}

// FenceStepOf is the step ctx carries.
func FenceStepOf(ctx context.Context) BeforeCommit {
	step, _ := ctx.Value(fenceStepKey{}).(BeforeCommit)
	return step
}

type beforeCommitKey struct{}

// WithoutBeforeCommit returns ctx with the commit mark's step taken off, its fence step kept.
func WithoutBeforeCommit(ctx context.Context) context.Context {
	return context.WithValue(ctx, beforeCommitKey{}, BeforeCommit(nil))
}
