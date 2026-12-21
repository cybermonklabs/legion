package delivery_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A review event invalidates GitHub's observation at the same head. A
// confirmed queue place still takes precedence. After dequeue, the verdict
// names the unread review decision until the repository-wide deadline.
// Beyond that deadline the native window gives way on both heads.
func TestAnUnsettledApprovalKeepsQueueAndStaleReadPrecedence(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Issue("ACME-1", "ACME", 1, "A")
	h.Issue("ACME-2", "ACME", 2, "A")
	base := h.Origin.SHA("main")
	one := h.Commit(base, "change one", map[string]string{"one.txt": "one\n"})
	two := h.Commit(base, "change two", map[string]string{"two.txt": "two\n"})
	h.Open(1, "ACME-1", one, "one", "main")
	h.Open(2, "ACME-2", two, "two", "main")
	for _, p := range []struct {
		n    int
		head string
	}{{1, one}, {2, two}} {
		h.Approve(p.n, p.head)
		h.Settle(p.n, p.head)
	}
	// verdict is the window's verdict of head, judged from the snapshot the evaluator loads.
	verdict := func(when, head string) mergewindow.HeadVerdict {
		t.Helper()
		snapshot, err := delivery.NewAttributor().LoadWindowSnapshot(t.Context(), h.Store.Pool, mergewindowtest.Repo, h.Clock.Now())
		if err != nil {
			t.Fatal(err)
		}
		verdicts := mergewindow.Evaluate(snapshot, nil).Heads
		i := slices.IndexFunc(verdicts, func(v mergewindow.HeadVerdict) bool { return v.Head == head })
		if i < 0 || len(verdicts[i].PullRequests) != 1 {
			t.Fatalf("%s: no verdict of one pull request at %s in %+v", when, head, verdicts)
		}
		return verdicts[i]
	}
	// posted runs one pass of the evaluator and answers the run it posted at head.
	posted := func(when, head string) mergewindowtest.PostedCheckRun {
		t.Helper()
		h.Pass()
		run, ok := h.GitHub.LatestCheckRun(head)
		if !ok {
			t.Fatalf("%s: the window posted no run at %s", when, head)
		}
		return run
	}
	// reviewsUnread distinguishes a missing current decision from a known denial.
	reviewsUnread := func(when string, n int) bool {
		t.Helper()
		read, err := delivery.ReadWindow(t.Context(), h.Store.Pool, mergewindowtest.Repo)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(read.PullRequests, func(p delivery.WindowPullRequest) bool { return p.Head.Number == n })
		if i < 0 {
			t.Fatalf("%s: ReadWindow answered no #%d: %+v", when, n, read.PullRequests)
		}
		facts := read.PullRequests[i].Facts
		if facts == nil {
			t.Fatalf("%s: ReadWindow has no facts for #%d", when, n)
		}
		return facts.GitHubReadiness == nil || facts.GitHubReadiness.Review == ""
	}
	// Deliver a review event without asking GitHub for a replacement observation.
	reviewID := 900
	unsettle := func(when string) {
		t.Helper()
		if reviewsUnread(when+" before its event", 1) {
			t.Fatalf("%s: no previous GitHub review decision to invalidate", when)
		}
		reviewID++
		h.Clock.Advance(time.Millisecond)
		h.Deliver(map[string]any{"kind": "review", "action": "submitted", "number": "1", "author": "alice", "review_id": strconv.Itoa(reviewID),
			"state": "approved", "commit_id": one, "head_sha": one, "submitted_at": h.Clock.Now().UTC().Format(time.RFC3339Nano)})
		if !reviewsUnread(when, 1) {
			t.Fatalf("%s: the review event left #1's prior GitHub decision usable", when)
		}
	}

	h.Enqueue(1)
	if run := posted("queued", one); run.Conclusion != "success" || run.Title != "In the merge queue: #1 lands" {
		t.Fatalf("#1's run once queued = %+v, want success In the merge queue: #1 lands", run)
	}
	unsettle("queued")
	if v := verdict("queued, its reviews unread", one); v.Conclusion != "success" || v.PullRequests[0].Kind != mergewindow.Queued {
		t.Fatalf("#1 queued with its reviews unread = %+v, want Queued and success", v)
	}
	if run := posted("queued, its reviews unread", one); run.Conclusion != "success" || run.Title != "In the merge queue: #1 lands" {
		t.Fatalf("#1's run queued with its reviews unread = %+v, want success In the merge queue: #1 lands", run)
	}

	// The queue refresh does not repair the review decision. Read GitHub
	// separately before checking that another review invalidates it again.
	h.Dequeue(1)
	h.ReadGitHub(1)
	unsettle("dequeued")
	if run := posted("dequeued, its decision unread", one); run.Conclusion != "failure" || run.Title != "Not judged: GitHub's review decision for #1" {
		t.Fatalf("#1's run out of the queue with its decision unread = %+v, want failure naming GitHub's review decision", run)
	}

	h.Clock.Advance(mergewindow.GitHubReadBound + time.Second)
	if !reviewsUnread("past the read bound", 1) || reviewsUnread("past the read bound", 2) {
		t.Fatal("past the read bound, want #1's reviews unread and #2's approval read")
	}
	unsettled, settled := verdict("past the read bound", one), verdict("past the read bound", two)
	if unsettled.Conclusion != settled.Conclusion || unsettled.Title != settled.Title || unsettled.PullRequests[0].Kind != settled.PullRequests[0].Kind {
		t.Fatalf("past the read bound, #1 with its reviews unread = %+v, want the verdict of #2, whose approval was read: %+v", unsettled, settled)
	}
	if !strings.Contains(unsettled.Title, "GitHub not read since ") || strings.Contains(unsettled.Title, "review decision") {
		t.Fatalf("past the read bound, #1's title = %q, want the repository's unread read and not its review decision", unsettled.Title)
	}
	runOne, runTwo := posted("past the read bound", one), posted("past the read bound", two)
	if runOne.Conclusion != runTwo.Conclusion || runOne.Title != runTwo.Title || runOne.Title != unsettled.Title {
		t.Fatalf("past the read bound, #1's run = %+v, want #2's run %+v, titled %q", runOne, runTwo, unsettled.Title)
	}
}
