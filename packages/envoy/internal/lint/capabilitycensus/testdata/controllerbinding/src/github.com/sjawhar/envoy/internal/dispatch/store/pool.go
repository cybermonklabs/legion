package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type BeforeCommit func(context.Context, pgx.Tx) error

type beforeRequestWriteCommitKey struct{}

type trackedTx struct {
	pgx.Tx
	beforeCommit BeforeCommit
}

func Begin(ctx context.Context) pgx.Tx {
	step, _ := ctx.Value(beforeRequestWriteCommitKey{}).(BeforeCommit)
	return &trackedTx{beforeCommit: step}
}

func (t *trackedTx) Commit(ctx context.Context) error {
	if t.beforeCommit != nil {
		if err := t.beforeCommit(ctx, t); err != nil {
			return err
		}
	}
	return t.Tx.Commit(ctx)
}

func WithBeforeRequestWriteCommit(ctx context.Context, step BeforeCommit) context.Context {
	earlier, _ := ctx.Value(beforeRequestWriteCommitKey{}).(BeforeCommit)
	return context.WithValue(ctx, beforeRequestWriteCommitKey{}, chainBeforeCommit(earlier, step))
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

func QueryRow(ctx context.Context, tx pgx.Tx, sql string) error {
	return tx.Exec(ctx, sql)
}
