package delivery_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTesterReapprovalQueueAndStalePrecedence(t *testing.T) {
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Issue("ACME-1", "ACME", 1, "A")
	base := h.Origin.SHA("main")
	head := h.Commit(base, "boundary change", map[string]string{"boundary.txt": "one\n"})
	h.Open(1, "ACME-1", head, "one", "main")
	h.Approve(1, head)
	h.Settle(1, head)
	post := func(want string) {
		t.Helper()
		h.Pass()
		run, ok := h.GitHub.LatestCheckRun(head)
		if !ok || run.Conclusion != "success" || !strings.HasPrefix(run.Title, want) {
			t.Fatalf("posted=%t conclusion=%q title=%q, want success with %q", ok, run.Conclusion, run.Title, want)
		}
		t.Logf("observed: %s %s", run.Conclusion, run.Title)
	}
	h.Enqueue(1)
	post("In the merge queue:")
	deliver := func(id string) {
		t.Helper()
		h.Deliver(map[string]any{"kind": "review", "action": "submitted", "number": "1", "author": "alice", "review_id": id,
			"state": "approved", "commit_id": head, "head_sha": head, "submitted_at": time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano)})
	}
	deliver("999")
	read, err := delivery.ReadWindow(t.Context(), h.Store.Pool, mergewindowtest.Repo)
	if err != nil || len(read.PullRequests) != 1 || read.PullRequests[0].Facts == nil || !slices.Contains(read.PullRequests[0].Facts.Unread, mergewindow.UnreadReviews) {
		t.Fatalf("queued replacement did not leave reviews unread: %+v, %v", read, err)
	}
	post("In the merge queue:")
	h.Dequeue(1)
	deliver("1000")
	h.Pass()
	before, ok := h.GitHub.LatestCheckRun(head)
	if !ok || before.Conclusion != "failure" || before.Title != "Not judged: the reviews of #1" {
		t.Fatalf("negative input, fresh unread approval: %+v, posted=%t", before, ok)
	}
	t.Logf("negative control: %s %s", before.Conclusion, before.Title)
	h.Clock.Advance(mergewindow.GitHubReadBound + time.Second)
	post("Not judged: GitHub not read since ")
}
