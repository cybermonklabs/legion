//go:build testhooks

package docs

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// copyHooks are the block texts copy's test hooks (blockTextsCopy.hooks), which only a test sets.
// The production build's copyHooks is struct{}, and its methods run nothing and answer what they
// are given.
type copyHooks struct {
	// hold replaces refs.HoldTexts for the negative control that stores every row's own text.
	hold func(ids []string, texts []*string) []refs.BlockSpan
	// now replaces the service clock for a test that advances the copy's rehold age.
	now func() time.Time
	// duringCopyBatch runs in each locked batch that writes (a copy, a sub-batch, a detach, a
	// replacement, a repair, a stored form batch, the naming of a version in rehold) at each of
	// its stages; an error from it at an open stage rolls the batch back.
	duringCopyBatch func(ctx context.Context, event copyEvent) error
	// duringVerifyRange runs in each check range, the verification sweep's and a document's own
	// check before the delete of its entry, as duringCopyBatch runs in a batch.
	duringVerifyRange func(ctx context.Context, event copyEvent) error
	// duringOversizedCopy runs in each transaction of a large key in place of duringCopyBatch or
	// duringVerifyRange, from its lock to its commit or rollback.
	duringOversizedCopy func(ctx context.Context, event copyEvent) error
	// oversizedGoDeadline is given a large key's scaled Go deadline and answers the one its
	// transaction runs under; the scaled one where it is nil.
	oversizedGoDeadline func(scaled time.Duration) time.Duration
	// duringCopyPlan runs in a plan's read-only transaction between its read of the rows and its
	// read of the generation.
	duringCopyPlan func(ctx context.Context, event copyEvent)
	// duringOwedEntry runs in the sweep's transaction that gives a document its owed entry and in
	// the guarded delete of an entry, as duringCopyBatch runs in a batch, and once before the
	// delete's transaction begins (copyStageChecked).
	duringOwedEntry func(ctx context.Context, event copyEvent) error
	// stopCopy is given each step once its transaction has committed and each plan once it is
	// made; where it answers true, the tick ends there, as a stop of the process would end it.
	stopCopy func(event copyEvent) bool
	// serverVersion is given the server_version_num a tick read and answers the one the tick goes
	// by; the read one where it is nil.
	serverVersion func(read int) int
}

// batchHook is duringCopyBatch, nil where a test set none.
func (h copyHooks) batchHook() func(context.Context, copyEvent) error { return h.duringCopyBatch }

// verifyHook is duringVerifyRange, nil where a test set none.
func (h copyHooks) verifyHook() func(context.Context, copyEvent) error { return h.duringVerifyRange }

// oversizedHook is duringOversizedCopy, nil where a test set none.
func (h copyHooks) oversizedHook() func(context.Context, copyEvent) error {
	return h.duringOversizedCopy
}

// owedHook is duringOwedEntry, nil where a test set none.
func (h copyHooks) owedHook() func(context.Context, copyEvent) error { return h.duringOwedEntry }

// oversizedDeadline is the Go deadline a large key's transaction runs under: what
// oversizedGoDeadline answers for scaled, or scaled where a test set none.
func (h copyHooks) oversizedDeadline(scaled time.Duration) time.Duration {
	if h.oversizedGoDeadline == nil {
		return scaled
	}
	return h.oversizedGoDeadline(scaled)
}

// planRead runs duringCopyPlan, where a test set one.
func (h copyHooks) planRead(ctx context.Context, event copyEvent) {
	if h.duringCopyPlan != nil {
		h.duringCopyPlan(ctx, event)
	}
}

// owedEntry runs duringOwedEntry, where a test set one.
func (h copyHooks) owedEntry(ctx context.Context, event copyEvent) error {
	if h.duringOwedEntry == nil {
		return nil
	}
	return h.duringOwedEntry(ctx, event)
}

// stops reports whether stopCopy, where a test set one, ends the tick at event.
func (h copyHooks) stops(event copyEvent) bool {
	return h.stopCopy != nil && h.stopCopy(event)
}

// serverVersionOf is the server_version_num the tick goes by: what serverVersion answers for read,
// or read where a test set none.
func (h copyHooks) serverVersionOf(read int) int {
	if h.serverVersion == nil {
		return read
	}
	return h.serverVersion(read)
}

// holdOverride answers the text-holding rule a test installed, or nil for refs.HoldTexts.
func (h copyHooks) holdOverride() func([]string, []*string) []refs.BlockSpan { return h.hold }

// clockOverride answers the copy clock a test installed, or nil for the service clock.
func (h copyHooks) clockOverride() func() time.Time { return h.now }
