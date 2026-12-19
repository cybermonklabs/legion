// Package store has lost Pool.begin and waitForOwnerRow, functions keyedwrite.Stops names.
package store

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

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

func (p *Pool) Begin(ctx context.Context) error { return p.pool.Begin(ctx) }

func (p *Pool) BeginTx(ctx context.Context, options pgxpool.TxOptions) error {
	return p.pool.BeginTx(ctx, options)
}

// OwnerLocker is what an owner lock is taken through.
type OwnerLocker interface {
	Exec(ctx context.Context, sql string, args ...any) error
}

// LockOwners takes the owners' lock.
func LockOwners(ctx context.Context, q OwnerLocker) error {
	return q.Exec(ctx, "select pg_advisory_xact_lock(1)")
}

// LockOwnersShared takes the owners' lock shared; no keyed path calls it any longer.
func LockOwnersShared(ctx context.Context, q OwnerLocker) error {
	return q.Exec(ctx, "select pg_advisory_xact_lock_shared(1)")
}

// BeginHolding begins a transaction holding its first locks.
func (p *Pool) BeginHolding(ctx context.Context) error { return p.pool.Begin(ctx) }

// RunHolding runs an attempt in a transaction holding its first locks.
func (p *Pool) RunHolding(ctx context.Context) error { return p.pool.Begin(ctx) }

// WaitForRefusedTry waits for the lock a try was refused.
func (p *Pool) WaitForRefusedTry(ctx context.Context) error { return p.pool.Begin(ctx) }

// WaitForOwnerRows waits for owner rows outside any transaction.
func (p *Pool) WaitForOwnerRows(ctx context.Context) error { return waitForOwnerRows(ctx, p) }

func waitForOwnerRows(ctx context.Context, p *Pool) error { return p.Begin(ctx) }

type rerunRows struct{}

func (*rerunRows) Next() bool { return false }

type rerunRow struct{}

func (rerunRow) Scan(dest ...any) error { return nil }

type rerunBatch struct{}

func (*rerunBatch) Exec() error     { return nil }
func (*rerunBatch) Query() error    { return nil }
func (*rerunBatch) QueryRow() error { return nil }
func (*rerunBatch) Close() error    { return nil }

type rerunBatchRow struct{}

func (rerunBatchRow) Scan(dest ...any) error { return nil }
