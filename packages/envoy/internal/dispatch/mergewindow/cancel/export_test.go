package cancel

import "time"

// SetClaimTiming gives w a claim span and a renewal interval of a test's own, in place of
// defaultClaimSpan and defaultRenewEvery: TestMergeGroupCancelCases's lost-claim row holds a
// renewal off past the claim's expiry.
func (w *Worker) SetClaimTiming(span, renewEvery time.Duration) {
	w.claimSpan, w.renewEvery = span, renewEvery
}
