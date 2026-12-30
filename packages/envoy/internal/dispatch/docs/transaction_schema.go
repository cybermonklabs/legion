package docs

import (
	"context"
	"errors"
	"sync/atomic"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type transactionSchemaKey struct{}

type transactionSchema struct {
	schema pmdoc.Schema
	final  bool
}

// UnderTransactionSchema runs an owning transaction callback. The callback stages its answer,
// fences its transaction with FenceTransactionSchema, and publishes only after Commit succeeds.
// Each unsuccessful attempt must roll back and release its resources before returning. The whole
// callback, including its refusals, runs again as often as an install overtakes an uncommitted
// attempt. Once ctx has ended, an overtaken attempt answers ctx's error in place of another run.
// A commit attempted at the database is final, including an ambiguous commit error.
func UnderTransactionSchema[T any](ctx context.Context, step func(context.Context) (T, error)) (T, error) {
	for {
		made, overtaken, err := attemptTransactionSchema(ctx, step)
		if !overtaken {
			return made, err
		}
		if err := ctx.Err(); err != nil {
			var zero T
			return zero, err
		}
	}
}

func attemptTransactionSchema[T any](ctx context.Context, step func(context.Context) (T, error)) (made T, overtaken bool, err error) {
	if _, held := ctx.Value(transactionSchemaKey{}).(*transactionSchema); held {
		made, err = step(ctx)
		return made, false, err
	}
	state := &transactionSchema{schema: pmdoc.ServedSchema()}
	made, err = step(context.WithValue(ctx, transactionSchemaKey{}, state))
	return made, !state.final && pmdoc.ServedSchema() != state.schema, err
}

// IsTransactionSchemaChanged reports a confirmed pre-commit schema refusal, not a database
// commit failure. Its transaction remains uncommitted and must be rolled back.
func IsTransactionSchemaChanged(err error) bool {
	return errors.Is(err, errSchemaMoved)
}

// CheckTransactionSchema refuses a stale attempt before a dependent effect. A callback still
// fences its commit: batches already sent remain private until that commit succeeds.
func CheckTransactionSchema(ctx context.Context) error {
	if state, held := ctx.Value(transactionSchemaKey{}).(*transactionSchema); held && pmdoc.ServedSchema() != state.schema {
		return errSchemaMoved
	}
	return nil
}

// FenceTransactionSchema preserves tx's operations and checks its actual commit boundary.
// Commit and Begin are the only overridden pgx.Tx methods: Begin keeps nested savepoints fenced;
// SendBatch, CopyFrom, Exec and queries retain pgx's behavior and remain in the same transaction.
func FenceTransactionSchema(ctx context.Context, tx pgx.Tx) pgx.Tx {
	state, held := ctx.Value(transactionSchemaKey{}).(*transactionSchema)
	if !held {
		return tx
	}
	return &schemaTransaction{Tx: tx, state: state, root: true}
}

type schemaTransaction struct {
	pgx.Tx
	state *transactionSchema
	root  bool
}

func (tx *schemaTransaction) Begin(ctx context.Context) (pgx.Tx, error) {
	nested, err := tx.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &schemaTransaction{Tx: nested, state: tx.state}, nil
}

func (tx *schemaTransaction) Commit(ctx context.Context) error {
	if hook := beforeTransactionSchemaCheck.Load(); hook != nil {
		(*hook)()
	}
	if pmdoc.ServedSchema() != tx.state.schema {
		return errSchemaMoved
	}
	if tx.root {
		tx.state.final = true
	}
	return tx.Tx.Commit(ctx)
}

var beforeTransactionSchemaCheck atomic.Pointer[func()]

// OnTransactionSchemaCheckForTest sets a hook after a transaction's judgments and batches,
// immediately before the schema check at Commit. nil clears it.
func OnTransactionSchemaCheckForTest(hook func()) {
	if hook == nil {
		beforeTransactionSchemaCheck.Store(nil)
		return
	}
	beforeTransactionSchemaCheck.Store(&hook)
}
