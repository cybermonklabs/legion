//go:build testhooks

package cireconcile

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
)

// testReset is the reset ResetForTest owes each of the reconciler's two loops: pass for Pass,
// verify for Verify. Each loop takes its own at its start, so the state only that loop touches is
// forgotten on that loop's goroutine and never written from another.
type testReset struct {
	pass, verify atomic.Bool
}

// ResetForTest forgets what the reconciler learned in memory about the heads it read, as a process
// that has just started knows nothing, so a head a test makes again after the test reset hook is
// read at once rather than after a backoff of the head the reset emptied away: the pass's waits,
// GitHub's names, the App check, the marks it read and when it served, and the verify loop's
// failures and the time it last listed the read requests. It leaves each loop a reset to take at
// its next start (takePassReset, takeVerifyReset) rather than writing that state itself: the
// verify loop lists its requests with no lease, so the test gate does not keep it out, and only
// each loop's own goroutine touches its state. The counters of the pass line are atomic and are
// zeroed here.
func (r *Reconciler) ResetForTest(_ context.Context) error {
	r.testReset.pass.Store(true)
	r.testReset.verify.Store(true)
	r.readRequestsRead.Store(0)
	r.readRequestCalls.Store(0)
	return nil
}

// takePassReset forgets the pass's state where ResetForTest left a reset for it. Pass calls it
// first.
func (r *Reconciler) takePassReset() {
	if !r.testReset.pass.Swap(false) {
		return
	}
	r.headWaits = nil
	r.githubNames = nil
	r.appCheckedAt = time.Time{}
	r.markedAt = time.Time{}
	r.markCursor = cistore.MarksCursor{}
	r.servedAt = time.Time{}
	r.servingSince = time.Time{}
}

// takeVerifyReset forgets the verify loop's state where ResetForTest left a reset for it. Verify
// calls it first.
func (r *Reconciler) takeVerifyReset() {
	if !r.testReset.verify.Swap(false) {
		return
	}
	r.verifyFailed = nil
	r.readFailed = nil
	r.readsListedAt = time.Time{}
}
