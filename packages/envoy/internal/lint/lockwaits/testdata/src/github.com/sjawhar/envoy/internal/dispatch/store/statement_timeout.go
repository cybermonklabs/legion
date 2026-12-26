// Package store stands in for the store: its lock-wait helpers and its owner locks.
package store

import (
	"context"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// LockWaiter runs a statement.
type LockWaiter interface {
	Exec(ctx context.Context, sql string, args ...any) (pgx.CommandTag, error)
}

// LiftDefaultStatementTimeout lifts the session's default statement_timeout for the statement
// queued after it.
const LiftDefaultStatementTimeout = `select set_config('statement_timeout', '0', true)`

// QueueLiftDefaultStatementTimeout queues LiftDefaultStatementTimeout.
func QueueLiftDefaultStatementTimeout(b *pgx.Batch) (restore func()) {
	b.Queue(LiftDefaultStatementTimeout)
	return func() {}
}

// StatementTimeoutSetting is the statement that sets the transaction's own statement_timeout.
func StatementTimeoutSetting(milliseconds int) string {
	return "set local statement_timeout = " + strconv.Itoa(milliseconds)
}

// ExecLockWait runs a lock past the role's default.
func ExecLockWait(ctx context.Context, q LockWaiter, sql string, args ...any) error {
	_, err := q.Exec(ctx, sql, args...)
	return err
}

// ExecLockWaitTag runs a lock past the role's default and answers its tag.
func ExecLockWaitTag(ctx context.Context, q LockWaiter, sql string, args ...any) (pgx.CommandTag, error) {
	return q.Exec(ctx, sql, args...)
}

// QueueLockWait queues a lock past the role's default.
func QueueLockWait(b *pgx.Batch, what, sql string, args ...any) {
	b.Queue(sql, args...)
}

// WriteBatch is a write phase's batch.
type WriteBatch struct {
	batch pgx.Batch
}

// QueueLockWait queues a lock past the role's default.
func (b *WriteBatch) QueueLockWait(what, sql string, args ...any) {
	b.batch.Queue(sql, args...)
}
