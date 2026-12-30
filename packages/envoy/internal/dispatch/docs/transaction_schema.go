package docs

import (
	"context"
	"errors"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type transactionSchemaKey struct{}

type transactionSchema struct {
	schema pmdoc.Schema
	final  bool
}

// UnderTransactionSchema runs an owning transaction callback. The callback stages its answer,
// fences its transaction with FenceTransactionSchema, and publishes only after Commit succeeds.
// Each unsuccessful attempt must roll back and release its resources before returning. An install
// that overtakes an uncommitted attempt repeats the whole callback once, including its refusals.
// An attempt whose COMMIT was sent to the database is final, including an ambiguous commit error.
func UnderTransactionSchema[T any](ctx context.Context, step func(context.Context) (T, error)) (T, error) {
	return underTransactionSchema(ctx, 2, step)
}

func underTransactionSchema[T any](ctx context.Context, attempts int, step func(context.Context) (T, error)) (T, error) {
	if _, held := ctx.Value(transactionSchemaKey{}).(*transactionSchema); held {
		return step(ctx)
	}
	for range attempts {
		state := &transactionSchema{schema: pmdoc.ServedSchema()}
		made, err := step(context.WithValue(ctx, transactionSchemaKey{}, state))
		if state.final || pmdoc.ServedSchema() == state.schema {
			return made, err
		}
	}
	var zero T
	return zero, ErrSchemaChangedDuringWrite
}

// IsTransactionSchemaChanged reports a confirmed pre-commit schema refusal, not a database
// commit failure. Its transaction remains uncommitted and must be rolled back.
func IsTransactionSchemaChanged(err error) bool {
	return errors.Is(err, errSchemaMoved)
}

// CheckTransactionSchema refuses a stale attempt before a dependent effect. A callback still
// fences its commit: batches already sent remain private until that commit succeeds.
func CheckTransactionSchema(ctx context.Context) error {
	if state, held := ctx.Value(transactionSchemaKey{}).(*transactionSchema); held {
		return state.check()
	}
	return nil
}

func (state *transactionSchema) check() error {
	if pmdoc.ServedSchema() != state.schema {
		return errSchemaMoved
	}
	return nil
}

// FenceTransactionSchema preserves tx's operations and checks its actual commit boundary, after
// the store's BeforeCommit steps (store.WithCommitCheck).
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
	if err := tx.state.check(); err != nil {
		return err
	}
	if !tx.root {
		return tx.Tx.Commit(ctx)
	}
	err := tx.Tx.Commit(store.WithCommitCheck(ctx, tx.state.check))
	var unsent *store.BeforeCommitError
	if !errors.As(err, &unsent) && !pgconn.SafeToRetry(err) {
		tx.state.final = true
	}
	return err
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
