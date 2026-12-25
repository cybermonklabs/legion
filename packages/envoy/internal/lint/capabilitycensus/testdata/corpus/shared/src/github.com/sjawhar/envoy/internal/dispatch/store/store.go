// Package store stands in for the server's store in the shared tree of the census's corpus:
// WithBeforeRequestWriteCommit chains a step onto those its context holds under
// beforeRequestWriteCommitKey, a key Census.RequestScoped names, as the store's own does;
// WithoutRequestWriteCommit takes those steps off (Census.RequestStrips); and Commit stands in for a
// transaction committed under a context, which runs the steps that context holds.
package store

import "context"

type BeforeCommit func(ctx context.Context) error

type beforeRequestWriteCommitKey struct{}

func WithBeforeRequestWriteCommit(ctx context.Context, step BeforeCommit) context.Context {
	earlier, _ := ctx.Value(beforeRequestWriteCommitKey{}).(BeforeCommit)
	return context.WithValue(ctx, beforeRequestWriteCommitKey{}, chainBeforeCommit(earlier, step))
}

func WithoutRequestWriteCommit(ctx context.Context) context.Context {
	return context.WithValue(ctx, beforeRequestWriteCommitKey{}, BeforeCommit(nil))
}

func chainBeforeCommit(first, then BeforeCommit) BeforeCommit {
	if first == nil {
		return then
	}
	if then == nil {
		return first
	}
	return func(ctx context.Context) error {
		if err := first(ctx); err != nil {
			return err
		}
		return then(ctx)
	}
}

func Commit(ctx context.Context) error {
	step, _ := ctx.Value(beforeRequestWriteCommitKey{}).(BeforeCommit)
	if step == nil {
		return nil
	}
	return step(ctx)
}
