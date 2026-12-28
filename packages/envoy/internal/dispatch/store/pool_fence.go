package store

import "context"

type (
	fenceStepKey   struct{}
	stepRefusedKey struct{}
)

// WithFenceStep returns ctx carrying step in the Legion fence's slot, which every transaction this
// pool opens under ctx, or a context derived from it, takes before it commits (BeforeCommit), but a
// ReadSnapshot, which is read-only and takes none, ahead of the request-write steps and the commit
// mark (WithBeforeRequestWriteCommit, WithBeforeCommit), so a transaction the fence refuses marks no
// key committed. The API puts the step of a Legion daemon's write here (legion.TransactionStep);
// WithBeforeRequestWriteCommit, WithoutRequestWriteCommit, WithBeforeCommit and WithoutBeforeCommit
// leave it as it is. A second call replaces the step of the first.
func WithFenceStep(ctx context.Context, step BeforeCommit) context.Context {
	return context.WithValue(ctx, fenceStepKey{}, step)
}

// FenceStepOf is the Legion fence's step ctx carries (WithFenceStep), nil where it carries none: a
// write of a request's that runs later on a context of its own (api's retryRecord) takes the step
// over with it, so it checks the fence before it commits as the request's own transactions do.
func FenceStepOf(ctx context.Context) BeforeCommit {
	step, _ := ctx.Value(fenceStepKey{}).(BeforeCommit)
	return step
}

// WithStepRefused returns ctx carrying refused, which Commit called with ctx, or a context derived
// from it, calls with a BeforeCommit step's error once that step has refused the transaction and
// before it rolls the transaction back. A caller that moved state of its own in memory on the
// commit's behalf before calling Commit sets it back there: the document ledger sets back the room
// cursors it advanced for the commit (docs' roomCursorMarks). The locks that end with the
// transaction are still held only where every statement of the step succeeded. PostgreSQL releases
// them as soon as a statement fails, before the rollback, so a writer that waits on one of them can
// go on before refused runs, and a caller whose state that writer reads keeps it from the writer
// with a lock of its own, as docs' commitConsuming holds the state of each room it captured until
// Commit returns. Commit then rolls back and returns the refusal as a *BeforeCommitError, as it does
// without refused. It is read from Commit's own context, not from the one the transaction was opened
// with.
func WithStepRefused(ctx context.Context, refused func(error)) context.Context {
	return context.WithValue(ctx, stepRefusedKey{}, refused)
}
