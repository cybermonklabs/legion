package delivery_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A persistent review failure leaves the check at neutral, not failure. A held verdict still
// fails. A transient failure is retried in TestATransientReviewFailureIsRetried.
func TestNotJudgedConclusionIsNeutralAndHeldIsFailure(t *testing.T) {
	t.Parallel()

	// Control: a held verdict produces a failure conclusion.
	t.Run("a held verdict is still a failure", func(t *testing.T) {
		t.Parallel()
		h := mergewindowtest.NewHarness(t, storetest.Open(t))
		h.Issue("ACME-1", "ACME", 1, "A")
		h.Issue("ACME-2", "ACME", 2, "A")
		base := h.Origin.SHA("main")
		eight := h.Commit(base, "change eight", map[string]string{"s.txt": "eight\n"})
		seven := h.Commit(base, "change seven", map[string]string{"s.txt": "seven\n"})
		h.Open(8, "ACME-1", eight, "eight", "main")
		h.Open(7, "ACME-2", seven, "seven", "main")
		h.Approve(8, eight)
		h.Approve(7, seven)
		h.Settle(8, eight)
		h.Settle(7, seven)
		h.Reconcile()
		h.Pass()
		run, ok := h.GitHub.LatestCheckRun(seven)
		if !ok {
			t.Fatal("no check run posted at #7's head")
		}
		if run.Conclusion != "failure" || !strings.HasPrefix(run.Title, "Held by ") {
			t.Fatalf("#7's check run = %+v, want failure with Held by", run)
		}
	})

	// A persistent review failure leaves the check at neutral, not failure.
	t.Run("a persistent review failure is neutral not failure", func(t *testing.T) {
		t.Parallel()
		h := mergewindowtest.NewHarness(t, storetest.Open(t))
		h.Issue("ACME-1", "ACME", 1, "A")
		h.Issue("ACME-2", "ACME", 2, "A")
		base := h.Origin.SHA("main")
		eight := h.Commit(base, "change eight", map[string]string{"s.txt": "eight\n"})
		seven := h.Commit(base, "change seven", map[string]string{"s.txt": "seven\n"})
		h.Open(8, "ACME-1", eight, "eight", "main")
		h.Open(7, "ACME-2", seven, "seven", "main")
		h.Approve(8, eight)
		h.Approve(7, seven)
		h.Settle(8, eight)
		h.Settle(7, seven)
		h.Reconcile()
		h.Pass()
		// Make #8's reviews incomplete: further pages answer no pull request.
		h.GitHub.Edit(8, func(p *mergewindowtest.Pull) { p.MoreReviewPages = true })
		h.Reconcile()
		h.Pass()
		run, ok := h.GitHub.LatestCheckRun(seven)
		if !ok {
			t.Fatal("no check run posted at #7's head after the persistent failure")
		}
		if run.Conclusion != "neutral" {
			t.Fatalf("#7's check conclusion after a persistent review failure = %q, want neutral", run.Conclusion)
		}
		if !strings.HasPrefix(run.Title, "Not judged: ") {
			t.Fatalf("#7's check title = %q, want Not judged:", run.Title)
		}
	})
}
