package store

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var saveTypedStatementTimeout = NewStatement("store.saveStatementTimeout", SaveStatementTimeout, Read)
var liftTypedStatementTimeout = NewStatement("store.liftDefaultStatementTimeout", LiftDefaultStatementTimeout, Read)
var restoreTypedStatementTimeout = NewStatement("store.restoreStatementTimeout", RestoreStatementTimeout, Read)

// ExecLockWait preserves a transaction's explicit timeout while lifting only its session default.
// The statement must do no work beyond taking a lock.
func (s Statement) ExecLockWait(ctx context.Context, tx pgx.Tx, args ...any) error {
	_, err := s.ExecLockWaitTag(ctx, tx, args...)
	return err
}

// ExecLockWaitTag is ExecLockWait for callers that need the lock's command tag.
func (s Statement) ExecLockWaitTag(ctx context.Context, tx pgx.Tx, args ...any) (pgconn.CommandTag, error) {
	var batch Batch
	batch.Queue(saveTypedStatementTimeout)
	batch.Queue(liftTypedStatementTimeout)
	var tag pgconn.CommandTag
	batch.Queue(s, args...).Exec(func(answered pgconn.CommandTag) error {
		tag = answered
		return nil
	})
	batch.Queue(restoreTypedStatementTimeout)
	if err := batch.Send(ctx, tx).Close(); err != nil {
		return pgconn.CommandTag{}, err
	}
	return tag, nil
}

// QueueLockWait brackets one lock with timeout save, lift and restore statements in the same batch.
// Like QueueLiftDefaultStatementTimeout, these brackets must not nest.
func (s Statement) QueueLockWait(batch *Batch, what string, args ...any) {
	batch.Queue(saveTypedStatementTimeout)
	batch.Queue(liftTypedStatementTimeout)
	queued := batch.Queue(s, args...)
	if what != "" {
		queued.what = what
		queued.Exec(nil)
	}
	batch.Queue(restoreTypedStatementTimeout)
}

// QueueWriteLockWait keeps the same timeout bracket and declaration when joining a write phase.
func (s Statement) QueueWriteLockWait(batch *WriteBatch, what string, args ...any) Queued {
	const control = "lift a lock wait's default statement_timeout"
	saveTypedStatementTimeout.QueueWrite(batch, control)
	liftTypedStatementTimeout.QueueWrite(batch, control)
	queued := s.QueueWrite(batch, what, args...)
	restoreTypedStatementTimeout.QueueWrite(batch, control)
	return queued
}
