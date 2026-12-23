// Package legion stands in for the Legion fence: the step a daemon's write's transactions take,
// and the context that carries it.
package legion

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TransactionStep is the step the fence's check makes for a daemon's write.
func TransactionStep(project string) store.BeforeCommit {
	return func(ctx context.Context, tx pgx.Tx) error { return tx.Exec(ctx, "select 1") }
}

type transactionStepKey struct{}

// WithTransactionStep returns ctx carrying step as a commit step, kept for TransactionStepOf.
func WithTransactionStep(ctx context.Context, step store.BeforeCommit) context.Context {
	return context.WithValue(store.WithBeforeCommit(ctx, step), transactionStepKey{}, step)
}

// TransactionStepOf is the fence's step ctx carries.
func TransactionStepOf(ctx context.Context) store.BeforeCommit {
	step, _ := ctx.Value(transactionStepKey{}).(store.BeforeCommit)
	return step
}
