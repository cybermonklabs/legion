package store

import "context"

// fenceStepKey holds the Legion fence's step (WithFenceStep), and stepRefusedKey the call a step's
// refusal makes before the rollback (WithStepRefused).
type (
	fenceStepKey   struct{}
	stepRefusedKey struct{}
)

// WithFenceStep returns ctx carrying step in the Legion fence's slot, which every transaction this
// pool opens under ctx, or a context derived from it, takes before it commits (BeforeCommit), ahead
// of the request-write steps and the commit mark (WithBeforeRequestWriteCommit, WithBeforeCommit), so
// a transaction the fence refuses marks no key committed. The API puts the step of a Legion daemon's
// write here (legion.TransactionStep); WithBeforeRequestWriteCommit, WithoutRequestWriteCommit,
// WithBeforeCommit and WithoutBeforeCommit leave it as it is. A second call replaces the step of the
// first.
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
// before it rolls the transaction back, so while the transaction still holds every lock it took.
// A caller that moved state of its own in memory on the commit's behalf before calling Commit sets
// it back there, where no writer waiting on one of those locks can read it yet: the document
// ledger sets back the room cursors it advanced for the commit (docs' roomCursorMarks). Commit then
// rolls back and returns the refusal as a *RolledBackBeforeCommit, as it does without refused. It
// is read from Commit's own context, not from the one the transaction was opened with.
func WithStepRefused(ctx context.Context, refused func(error)) context.Context {
	return context.WithValue(ctx, stepRefusedKey{}, refused)
}

// RolledBackBeforeCommit is what Commit returns when a BeforeCommit step refused the transaction:
// the transaction was rolled back and no COMMIT was sent, so nothing it wrote committed, and the
// caller knows that, as it does not for a COMMIT that failed. Err is the step's own error, and
// Unwrap returns it, so errors.Is and errors.As find the step's error through it (the keyed layer's
// own refusals, the fence's legion.StaleEpochError).
type RolledBackBeforeCommit struct {
	Err error
}

func (e *RolledBackBeforeCommit) Error() string {
	return "the transaction was rolled back before its COMMIT: " + e.Err.Error()
}

func (e *RolledBackBeforeCommit) Unwrap() error { return e.Err }
