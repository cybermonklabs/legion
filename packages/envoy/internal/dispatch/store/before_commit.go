package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// BeforeCommit is a step a transaction takes just before COMMIT, inside that transaction.
// An error rolls the transaction back, and Commit returns that error.
type BeforeCommit func(ctx context.Context, tx pgx.Tx) error

// BeforeCommitError is the failure of a transaction's BeforeCommit step: the transaction rolled
// back and its COMMIT was never sent, so nothing it wrote is stored. Err is the step's own failure,
// which errors.Is and errors.As reach and whose message it keeps. A caller that must tell a write
// that may have landed from one that did not reads it: a step the caller's deadline ended is
// still a COMMIT that never ran, though pgx reports the step's statement as sent.
type BeforeCommitError struct {
	Err error
}

func (e *BeforeCommitError) Error() string { return e.Err.Error() }

func (e *BeforeCommitError) Unwrap() error { return e.Err }

type beforeCommitKey struct{}
type beforeRequestWriteCommitKey struct{}

// beforeCommitOf is the step baseConn.BeginTx installs on a transaction opened under ctx: its
// request-write steps, in installation order, then its ordinary steps, in installation order.
func beforeCommitOf(ctx context.Context) BeforeCommit {
	ordinary, _ := ctx.Value(beforeCommitKey{}).(BeforeCommit)
	requestWrite, _ := ctx.Value(beforeRequestWriteCommitKey{}).(BeforeCommit)
	return chainBeforeCommit(requestWrite, ordinary)
}

func chainBeforeCommit(first, then BeforeCommit) BeforeCommit {
	if first == nil {
		return then
	}
	if then == nil {
		return first
	}
	return func(ctx context.Context, tx pgx.Tx) error {
		if err := first(ctx, tx); err != nil {
			return err
		}
		return then(ctx, tx)
	}
}

// WithBeforeRequestWriteCommit adds a step on every transaction a store.Pool opens under ctx or a
// context derived from it, before ordinary steps. Steps in this slot run in installation order. An
// independent side effect must use WithoutRequestWriteCommit to omit them without removing
// ordinary steps.
func WithBeforeRequestWriteCommit(ctx context.Context, step BeforeCommit) context.Context {
	earlier, _ := ctx.Value(beforeRequestWriteCommitKey{}).(BeforeCommit)
	return context.WithValue(ctx, beforeRequestWriteCommitKey{}, chainBeforeCommit(earlier, step))
}

// WithoutRequestWriteCommit leaves ordinary before-commit steps on a side effect's context.
func WithoutRequestWriteCommit(ctx context.Context) context.Context {
	return context.WithValue(ctx, beforeRequestWriteCommitKey{}, BeforeCommit(nil))
}

// WithBeforeCommit returns ctx carrying step, which every transaction this pool opens under ctx,
// or a context derived from it, takes before it commits (BeforeCommit). A keyed write marks its
// Idempotency-Key committed this way, in the transaction of the write itself (api/request_keys.go).
// A step already on ctx stays: it runs first, then step, and the first error ends the commit, so
// a layer that installs its step inside another's keeps both. A transaction already failed when
// its caller commits it skips the steps: pgx answers that commit with its own rollback error, as
// it would without one.
func WithBeforeCommit(ctx context.Context, step BeforeCommit) context.Context {
	earlier, _ := ctx.Value(beforeCommitKey{}).(BeforeCommit)
	step = chainBeforeCommit(earlier, step)
	return context.WithValue(ctx, beforeCommitKey{}, step)
}

// WithoutBeforeCommit returns ctx with both request-write and ordinary steps taken off, for a
// transaction that writes none of the request's own work: the document rooms' conditional-edit queue takes its
// bookkeeping transaction this way (docs.Service.admitConditionalEdit), since it commits before
// the request's write and a crash between the two must leave the key for the repeat to run rather
// than answer it KEY_COMMITTED for a write nobody made. The writing check's events log opens the
// transaction of each row with it (Store.InsertWritingCheckEvent): the row is the check's record
// of the request's write and no part of that write, so its transaction must not take the step
// that marks the request's key committed.
func WithoutBeforeCommit(ctx context.Context) context.Context {
	return context.WithValue(WithoutRequestWriteCommit(ctx), beforeCommitKey{}, BeforeCommit(nil))
}
