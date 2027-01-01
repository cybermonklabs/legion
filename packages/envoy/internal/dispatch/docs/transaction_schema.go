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

type writeRefusal interface{ EndsWrite() bool }

// UnderTransactionSchema runs an owning transaction callback. The callback stages its answer,
// fences its transaction with FenceTransactionSchema, and publishes only after Commit succeeds.
// Each unsuccessful attempt must roll back and release its resources before returning. The whole
// callback, including its refusals, runs again as often as an install overtakes an uncommitted
// attempt. Once ctx has ended, an overtaken attempt answers ctx's error in place of another run.
// An attempt whose COMMIT was sent to the database is final, including an ambiguous commit error,
// except where the error proves that nothing is stored (store.CommitStoredNothing).
// A refusal that ends the write itself (an error whose EndsWrite answers true, or an answer that
// called EndWrite) is final too: another run would ask again what the refusal has already decided.
// So is an attempt that returns the Legion fence's refusal (store.ErrFenceRefused): the fence only
// rises, so a second run of the refused write could store nothing and could only answer something
// else. A failed room can hand that refusal to another write, which then ends with the answer that it
// gets without an install. A callback that stages that refusal as its answer returns it as its error
// as well.
// A repeat keeps the turn of the attempt's write (store.KeepPlaceForRepeat).
func UnderTransactionSchema[T any](ctx context.Context, step func(context.Context) (T, error)) (T, error) {
	if transactionSchemaOf(ctx) != nil {
		return step(ctx)
	}
	var state *transactionSchema
	ctx, release := store.KeepPlaceForRepeat(ctx, func() bool { return state.overtaken() })
	defer release()
	for attempt := 0; ; attempt++ {
		state = &transactionSchema{schema: pmdoc.ServedSchema()}
		made, err := step(context.WithValue(ctx, transactionSchemaKey{}, state))
		var refusal writeRefusal
		if errors.As(err, &refusal) && refusal.EndsWrite() || errors.Is(err, store.ErrFenceRefused) {
			state.final = true
		}
		if !state.overtaken() {
			return made, err
		}
		if attempt == 1 {
			var zero T
			return zero, errSchemaMoved
		}
		if err := ctx.Err(); err != nil {
			var zero T
			return zero, err
		}
	}
}

// EndWrite makes the run of UnderTransactionSchema that ctx belongs to the last one. A callback that
// stages the answer of a refusal, and so returns no error, calls it where the refusal ends the write.
func EndWrite(ctx context.Context) {
	if state := transactionSchemaOf(ctx); state != nil {
		state.final = true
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

// JudgeUnderSchema judges what a write rests on under one schema, and answers that schema. Inside
// UnderTransactionSchema it judges once: the write that an install overtakes runs again, and the
// judgment with it.
func JudgeUnderSchema[T any](ctx context.Context, judge func(pmdoc.Schema) (T, error)) (T, pmdoc.Schema, error) {
	state := transactionSchemaOf(ctx)
	if state == nil {
		return pmdoc.UnderOneSchema(ctx, judge)
	}
	made, err := judge(state.schema)
	if moved := state.check(); moved != nil {
		var zero T
		return zero, pmdoc.Schema{}, moved
	}
	return made, state.schema, err
}

// FenceTransactionSchema preserves tx's operations and checks the served schema again where only the
// database's COMMIT is left to send (store.WithCommitCheck).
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
		return &store.CommitNotSentError{Err: err}
	}
	if !tx.root {
		return tx.Tx.Commit(ctx)
	}
	err := tx.Tx.Commit(store.WithCommitCheck(ctx, tx.state.check))
	if !store.CommitStoredNothing(err) {
		tx.state.final = true
	}
	return err
}
