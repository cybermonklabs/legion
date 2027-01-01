package delivery_test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

// The ordinary census reads both pages, not the stale search index. The
// window uses GitHub's current review decision, not an earlier local vote.
// An unqueued pull request whose current head requires review holds nothing.
func TestWindowReconcileFindsEveryOpenPullRequest(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Issue("ACME-1", "ACME", 1, "A")
	h.Issue("ACME-2", "ACME", 3, "C")
	h.Issue("ACME-3", "ACME", 1, "D")
	h.Issue("ACME-4", "ACME", 1, "B")
	base := h.Origin.SHA("main")
	head1 := h.Commit(base, "head 1", map[string]string{"s.txt": "one\n"})
	head2 := h.Commit(base, "head 2", map[string]string{"s.txt": "two\n", "u.txt": "two\n"})
	head3 := h.Commit(base, "head 3", map[string]string{"w.txt": "three\n"})
	earlier := h.Commit(base, "head 102, approved", map[string]string{"x.txt": "one hundred and two\n"})
	head102 := h.Commit(earlier, "head 102, after its approval", map[string]string{"u.txt": "one hundred and two\n"})
	approve := func(n int, commit string) {
		h.GitHub.Edit(n, func(p *mergewindowtest.Pull) {
			p.Approvals = []mergewindowtest.Review{{Reviewer: "alice", Commit: commit, WriteAccess: true}}
			p.ReviewDecision = "APPROVED"
		})
	}
	h.Open(1, "ACME-1", head1, "b1", "main")
	approve(1, head1)
	h.Settle(1, head1)
	h.Open(2, "ACME-2", head2, "b2", "main")
	approve(2, head2)
	h.Settle(2, head2)
	h.Open(3, "ACME-3", head3, "b3", "main")
	h.Settle(3, head3)
	for n := 4; n <= 101; n++ {
		h.GitHub.SetPull(mergewindowtest.Pull{Number: n, Head: fmt.Sprintf("%040x", n), HeadRef: fmt.Sprintf("b%d", n),
			BaseRef: "main", ReviewDecision: "REVIEW_REQUIRED", Mergeable: mergewindow.MergeableYes})
	}
	h.Open(102, "ACME-4", head102, "b102", "main")
	h.GitHub.Edit(102, func(p *mergewindowtest.Pull) {
		p.Approvals = []mergewindowtest.Review{{Reviewer: "alice", Commit: earlier, WriteAccess: true, Dismissed: true}}
		p.ReviewDecision = "REVIEW_REQUIRED"
	})
	h.Settle(102, head102)
	h.GitHub.StaleSearch()

	var logs logtest.Buffer
	reconcile := delivery.NewWindowReconcile(h.Store.Pool, h.GitHubClient(), h.CI, []string{mergewindowtest.Repo}, slog.New(slog.NewJSONHandler(&logs, nil)))
	if err := reconcile.Pass(t.Context()); err != nil {
		t.Fatalf("the window reconcile: %v", err)
	}
	h.ReadGitHubSweep()
	h.Pass()

	verdict := func(t *testing.T, name, head string) mergewindowtest.PostedCheckRun {
		t.Helper()
		run, ok := h.GitHub.LatestCheckRun(head)
		if !ok {
			t.Fatalf("%s got no verdict: the window posted no run at its head %s", name, head)
		}
		if strings.HasPrefix(run.Title, "Not judged: ") {
			t.Fatalf("%s got no verdict: its run is %q\n%s", name, run.Title, run.Summary)
		}
		return run
	}
	lineOf := func(run mergewindowtest.PostedCheckRun, n int) string {
		for line := range strings.SplitSeq(run.Summary, "\n\n") {
			if strings.HasPrefix(line, fmt.Sprintf("#%d (", n)) {
				return line
			}
		}
		return ""
	}
	heldBy := func(run mergewindowtest.PostedCheckRun) []string {
		names, held := strings.CutPrefix(run.Title, "Held by ")
		if !held {
			return nil
		}
		return strings.Split(names, ", ")
	}

	t.Run("a pull request approved at its head, which the search leaves out, gets a verdict and holds a lower-ranked one", func(t *testing.T) {
		run1 := verdict(t, "#1", head1)
		if line := lineOf(run1, 1); !strings.Contains(line, "; GitHub approved)") {
			t.Errorf("#1's line = %q; want #1's GitHub review decision", line)
		}
		run2 := verdict(t, "#2", head2)
		if line := lineOf(run2, 2); run2.Conclusion != "failure" || !slices.Contains(heldBy(run2), "#1") || !strings.Contains(line, "would add a conflict to #1 (") {
			t.Errorf("#2's run = %s %q\n%s\nwant a failure held by #1, whose change to s.txt #2's conflicts with", run2.Conclusion, run2.Title, run2.Summary)
		}
	})
	t.Run("a second-page pull request whose approval GitHub no longer reports at its head gets no verdict and holds nothing", func(t *testing.T) {
		var observedHead, review string
		if err := h.Store.Pool.QueryRow(t.Context(), `
			select coalesce(github_readiness->>'head', ''), coalesce(github_readiness->>'review', '')
			from pull_request_window_facts where repo = $1 and number = 102`,
			mergewindowtest.Repo).Scan(&observedHead, &review); err != nil {
			t.Fatalf("#102's readiness observation: %v", err)
		}
		if observedHead != head102 || review != "REVIEW_REQUIRED" {
			t.Fatalf("#102's observation = (%s, %s), want (%s, REVIEW_REQUIRED)", observedHead, review, head102)
		}
		if run, ok := h.GitHub.LatestCheckRun(head102); ok {
			t.Fatalf("#102 got a native verdict before GitHub reported approval: %s %q\n%s", run.Conclusion, run.Title, run.Summary)
		}
		run2, ok := h.GitHub.LatestCheckRun(head2)
		if !ok {
			t.Fatalf("the window posted no run at #2's head %s", head2)
		}
		if got := heldBy(run2); !slices.Equal(got, []string{"#1"}) {
			t.Fatalf("#2's run = %s %q\n%s\nwant #2 held only by #1", run2.Conclusion, run2.Title, run2.Summary)
		}
	})
	t.Run("a fresh approval lets the second-page pull request hold by rank", func(t *testing.T) {
		h.Approve(102, head102)
		h.Pass()
		run102 := verdict(t, "#102", head102)
		if line := lineOf(run102, 102); !strings.Contains(line, "; GitHub approved)") {
			t.Errorf("#102's line = %q; want its GitHub review decision at %s", line, head102[:7])
		}
		run2 := verdict(t, "#2", head2)
		if !slices.Contains(heldBy(run2), "#102") || !strings.Contains(run2.Summary, "conflict to #102 (") {
			t.Errorf("#2's run = %s %q\n%s\nwant #2 held by #102, whose change to u.txt #2's conflicts with", run2.Conclusion, run2.Title, run2.Summary)
		}
	})
	t.Run("an open pull request with no approval and no queue place gets no verdict", func(t *testing.T) {
		var state, factsHead string
		var draft *bool
		var queued, queueDue bool
		var review string
		var reviews int
		if err := h.Store.Pool.QueryRow(t.Context(), `
			select h.state, f.head_sha, f.draft, f.queued, f.queue_request is not null, coalesce(f.github_readiness->>'review', ''),
				(select count(*) from pull_request_reviews r where r.repo = f.repo and r.number = f.number)
			from pull_request_window_facts f join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number
			where f.repo = $1 and f.number = 3`, mergewindowtest.Repo).Scan(&state, &factsHead, &draft, &queued, &queueDue, &review, &reviews); err != nil {
			t.Fatalf("#3's head row and facts: %v", err)
		}
		if state != "open" || factsHead != head3 || draft == nil || *draft || queued || queueDue || review != "REVIEW_REQUIRED" || reviews != 0 {
			t.Fatalf("#3: state=%s facts=%s draft=%v queued=%t due=%t review=%q records=%d; want an open, unqueued review denial at %s with no local review", state, factsHead, draft, queued, queueDue, review, reviews, head3)
		}
		if run, ok := h.GitHub.LatestCheckRun(head3); ok {
			t.Errorf("#3 got a verdict: %s %q\n%s", run.Conclusion, run.Title, run.Summary)
		}
	})
	t.Run("the pass's cost names the list pages it read", func(t *testing.T) {
		const message = "dispatch: merge window reconcile pass"
		lines := strings.Split(strings.TrimSpace(logs.Lines(message)), "\n")
		if len(lines) != 1 {
			t.Fatalf("the reconcile logged %d lines %q, want one: %q", len(lines), message, lines)
		}
		var logged struct {
			OpenPages int `json:"open_pages"`
		}
		if err := json.Unmarshal([]byte(lines[0]), &logged); err != nil {
			t.Fatalf("the pass's line %q: %v", lines[0], err)
		}
		if logged.OpenPages != 2 {
			t.Errorf("the legacy pass logged %d pages of the open pull request list, want 2: #1 to #100, then #101 and #102\n%s", logged.OpenPages, lines[0])
		}
	})
}
