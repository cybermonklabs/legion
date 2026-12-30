package docs

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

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
// Each unsuccessful attempt must roll back and release its resources before returning. The whole
// callback, including its refusals, runs again as often as an install overtakes an uncommitted
// attempt. Once ctx has ended, an overtaken attempt answers ctx's error in place of another run.
// An attempt whose COMMIT was sent to the database is final, including an ambiguous commit error.
// A repeat keeps the turn of the attempt's write (store.KeepPlaceForRepeat).
func UnderTransactionSchema[T any](ctx context.Context, step func(context.Context) (T, error)) (T, error) {
	if transactionSchemaOf(ctx) != nil {
		return step(ctx)
	}
	var state *transactionSchema
	ctx, release := store.KeepPlaceForRepeat(ctx, func() bool { return state.overtaken() })
	defer release()
	for {
		state = &transactionSchema{schema: pmdoc.ServedSchema()}
		made, err := step(context.WithValue(ctx, transactionSchemaKey{}, state))
		if !state.overtaken() {
			return made, err
		}
		if err := ctx.Err(); err != nil {
			var zero T
			return zero, err
		}
	}
}

func transactionSchemaOf(ctx context.Context) *transactionSchema {
	state, _ := ctx.Value(transactionSchemaKey{}).(*transactionSchema)
	return state
}

func (state *transactionSchema) overtaken() bool { return !state.final && state.check() != nil }

// IsTransactionSchemaChanged reports a confirmed pre-commit schema refusal, not a database
// commit failure. Its transaction remains uncommitted and must be rolled back.
func IsTransactionSchemaChanged(err error) bool {
	return errors.Is(err, errSchemaMoved)
}

// CheckTransactionSchema refuses a stale attempt before a dependent effect. A callback still
// fences its commit: batches already sent remain private until that commit succeeds.
func CheckTransactionSchema(ctx context.Context) error {
	if state := transactionSchemaOf(ctx); state != nil {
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

// FenceTransactionSchema preserves tx's operations and checks the served schema again where only the
// database's COMMIT is left to send (store.CommitChecked).
// Commit and Begin are the only overridden pgx.Tx methods: Begin keeps nested savepoints fenced;
// SendBatch, CopyFrom, Exec and queries retain pgx's behavior and remain in the same transaction.
func FenceTransactionSchema(ctx context.Context, tx pgx.Tx) pgx.Tx {
	state := transactionSchemaOf(ctx)
	if state == nil {
		return tx
	}
	return &schemaTransaction{Tx: tx, state: state, root: true}
}

type schemaTransaction struct {
	pgx.Tx
	state *transactionSchema
	root  bool
}

func (tx *schemaTransaction) Unwrapped() pgx.Tx { return tx.Tx }

func (tx *schemaTransaction) Begin(ctx context.Context) (pgx.Tx, error) {
	nested, err := tx.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &schemaTransaction{Tx: nested, state: tx.state}, nil
}

func (tx *schemaTransaction) Commit(ctx context.Context) error {
	beforeTransactionSchemaCheck()
	if err := tx.state.check(); err != nil {
		return err
	}
	if !tx.root {
		return tx.Tx.Commit(ctx)
	}
	err := store.CommitChecked(ctx, tx.Tx, tx.state.check)
	if !store.CommitWasNotSent(err) {
		tx.state.final = true
	}
	return err
}
