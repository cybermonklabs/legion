// Package store stands in for the store: the shared pool, which a queryer may hold, and the
// owner locks, which take their locks through the value they are handed.
package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Pool is the shared pool.
type Pool struct{}

func (*Pool) Exec(ctx context.Context, sql string, args ...any) error       { return nil }
func (*Pool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row { return nil }
func (*Pool) SendBatch(ctx context.Context, batch any) error                { return nil }
func (*Pool) Begin(ctx context.Context) (pgx.Tx, error)                     { return nil, nil }

// OwnerLocker is what an owner lock is taken through: a transaction, or the pool.
type OwnerLocker interface {
	Exec(ctx context.Context, sql string, args ...any) error
}

// LockOwners takes each owner's lock.
func LockOwners(ctx context.Context, q OwnerLocker, owners ...string) error {
	return q.Exec(ctx, "select pg_advisory_xact_lock(hashtext($1))", owners)
}

// LockOwnersShared takes each owner's lock shared.
func LockOwnersShared(ctx context.Context, q OwnerLocker, owners ...string) error {
	return q.Exec(ctx, "select pg_advisory_xact_lock_shared(hashtext($1))", owners)
}
