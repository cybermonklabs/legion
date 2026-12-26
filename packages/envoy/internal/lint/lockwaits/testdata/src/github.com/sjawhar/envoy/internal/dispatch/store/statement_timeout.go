// Package store stands in for the store: its lock-wait helpers and its owner locks.
package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Conn is a pooled connection that holds no transaction.
type Conn interface {
	Exec(ctx context.Context, sql string, args ...any) (pgx.CommandTag, error)
}

// LiftDefaultStatementTimeout lifts the session's default statement_timeout for the statement
// queued after it.
const LiftDefaultStatementTimeout = `select set_config('statement_timeout', '0', true)`

// ExecLockWait runs a lock past the role's default.
func ExecLockWait(ctx context.Context, tx pgx.Tx, sql string, args ...any) error {
	_, err := tx.Exec(ctx, sql, args...)
	return err
}

// ExecLockWaitTag runs a lock past the role's default and answers its tag.
func ExecLockWaitTag(ctx context.Context, tx pgx.Tx, sql string, args ...any) (pgx.CommandTag, error) {
	return tx.Exec(ctx, sql, args...)
}

// ExecSessionLockWait takes a session-level lock past the role's default.
func ExecSessionLockWait(ctx context.Context, conn Conn, sql string, args ...any) error {
	_, err := conn.Exec(ctx, LiftDefaultStatementTimeout+"; "+sql, args...)
	return err
}

// LockBatch is a batch that queues lock waits.
type LockBatch struct {
	batch pgx.Batch
}

// QueueLockWait queues a lock past the role's default.
func QueueLockWait(b *LockBatch, what, sql string, args ...any) {
	b.batch.Queue(sql, args...)
}

// WriteBatch is a write phase's batch.
type WriteBatch struct {
	batch pgx.Batch
}

// QueueLockWait queues a lock past the role's default.
func (b *WriteBatch) QueueLockWait(what, sql string, args ...any) {
	b.batch.Queue(sql, args...)
}
