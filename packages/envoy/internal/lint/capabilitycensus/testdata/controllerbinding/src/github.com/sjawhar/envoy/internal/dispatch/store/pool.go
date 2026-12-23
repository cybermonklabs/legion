package store

import "context"

type BeforeCommit func(context.Context, *Tx) error

type beforeRequestWriteCommitKey struct{}

type Tx struct{ beforeCommit BeforeCommit }

func Begin(ctx context.Context) *Tx {
	step, _ := ctx.Value(beforeRequestWriteCommitKey{}).(BeforeCommit)
	return &Tx{beforeCommit: step}
}

func (tx *Tx) Exec(context.Context, string) error { return nil }

func (tx *Tx) Commit(ctx context.Context) error {
	if tx.beforeCommit != nil {
		if err := tx.beforeCommit(ctx, tx); err != nil {
			return err
		}
	}
	return nil
}

func (tx *Tx) Rollback(context.Context) error { return nil }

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
	return func(ctx context.Context, tx *Tx) error {
		if err := first(ctx, tx); err != nil {
			return err
		}
		return then(ctx, tx)
	}
}
