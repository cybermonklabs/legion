// Package store is the store whose Pool has lost begin, a function keyedwrite.Stops names.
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

// RawLeasePool is the lease pool's raw handle, whose statement methods keyedwrite.Stops names.
type RawLeasePool struct{ pool *pgxpool.Pool }

func (p *RawLeasePool) Exec(ctx context.Context, sql string, args ...any) error {
	return p.pool.Exec(ctx, sql, args...)
}

func (p *RawLeasePool) Query(ctx context.Context, sql string, args ...any) error {
	return p.pool.Query(ctx, sql, args...)
}

func (p *RawLeasePool) QueryRow(ctx context.Context, sql string, args ...any) error {
	return p.pool.QueryRow(ctx, sql, args...)
}

func (p *RawLeasePool) Begin(ctx context.Context) error { return p.pool.Begin(ctx) }

func (p *RawLeasePool) BeginTx(ctx context.Context, options pgxpool.TxOptions) error {
	return p.pool.BeginTx(ctx, options)
}
