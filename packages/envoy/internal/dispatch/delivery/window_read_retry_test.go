package delivery

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// A transient review failure is retried: the read fails once and the retry succeeds, so
// the pull request whose reviews failed is judged, not left at Not judged.
func TestATransientReviewFailureIsRetried(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	// #8 is approved, with more review pages. The first further-page read is refused, then answered.
	fake.mu.Lock()
	eight := withReviewPage(windowTestPull(8, "main"), windowMorePages())
	fake.pulls = []map[string]any{windowTestPull(7, "main"), eight}
	fake.reviewsRefuseCount = 1
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the pass with a transient failure: %v", err)
	}
	// After the retry, #8's reviews should be read (not unread).
	p := windowFactsOf(t, r, 8)
	if p.Facts != nil && slices.Contains(p.Facts.Unread, mergewindow.UnreadReviews) {
		t.Fatalf("#8's reviews after a transient failure = unread, want read after retry")
	}
}
