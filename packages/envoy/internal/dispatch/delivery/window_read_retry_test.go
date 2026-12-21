package delivery

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// A further page of a pull request's reviews that GitHub answers with a 502 is retried, as
// retryGitHubPage does for every other page read. The retry sleeps githubPageBackoff (1 s), so
// the test moves the fake clock past it with callPastPageRetries. After the retry the reviews
// are read, not left at Not judged.
func TestATransientReviewFailureIsRetried(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	// #8 is approved, with a second page of reviews. The first further-page read answers 502,
	// then the retry answers normally.
	fake.mu.Lock()
	eight := withReviewPage(windowTestPull(8, "main"), windowMorePages())
	fake.pulls = []map[string]any{windowTestPull(7, "main"), eight}
	fake.reviewsBadGatewayCount = 1
	fake.mu.Unlock()
	if err := callPastPageRetries(t, r, func() error { return r.Pass(t.Context()) }, time.Second); err != nil {
		t.Fatalf("the pass with a transient 502: %v", err)
	}
	// After the retry, #8's reviews must be read.
	p := windowFactsOf(t, r, 8)
	if p.Facts == nil {
		t.Fatal("#8 has no facts after the retried read")
	}
	if slices.Contains(p.Facts.Unread, mergewindow.UnreadReviews) {
		t.Fatalf("#8's reviews after a retried 502 = unread, want read")
	}
}
