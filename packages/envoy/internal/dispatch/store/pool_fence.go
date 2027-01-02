package store

import (
	"context"
	"errors"
)

type fenceStepKey struct{}

// ErrFenceRefused is the refusal of a transaction whose write a raise of the Legion fence overtook
// (legion.StaleEpochError is it, by errors.Is). A step that could not read the fence returns another
// error.
var ErrFenceRefused = errors.New("the Legion fence refused the transaction")

// WithFenceStep returns ctx carrying step in the Legion fence's slot, which every transaction this
// pool opens under ctx, or a context derived from it, takes before it commits (BeforeCommit), but one
// that began read-only, ahead of the request-write steps and the commit mark
// (WithBeforeRequestWriteCommit, WithBeforeCommit), so a transaction the fence refuses marks no key
// committed: a mark that a write batch carried earlier (WithBatchableBeforeCommit) rolls back with
// the refused transaction. It runs also where the transaction's record holds no write, such as a
// request's own books. The API puts the step of a Legion daemon's write here (legion.TransactionStep);
// WithBeforeRequestWriteCommit, WithBeforeCommit, WithBatchableBeforeCommit and AsideFromRequest leave
// it as it is. A second call replaces the step of the first.
func WithFenceStep(ctx context.Context, step BeforeCommit) context.Context {
	return context.WithValue(ctx, fenceStepKey{}, step)
}

// FenceStepOf is the Legion fence's step ctx carries (WithFenceStep), nil where it carries none: a
// write of a request's that runs later on a context of its own (api's RetryRecord) takes the step
// over with it, so it checks the fence before it commits as the request's own transactions do.
func FenceStepOf(ctx context.Context) BeforeCommit {
	step, _ := ctx.Value(fenceStepKey{}).(BeforeCommit)
	return step
}
