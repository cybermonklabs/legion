package delivery_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestWindowSnapshotConsumesSelectedLayer(t *testing.T) {
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Issue("ACME-1", "ACME", 3, "A")
	h.Issue("ACME-2", "ACME", 1, "B")
	base := h.Origin.SHA("main")
	localHead := h.Commit(base, "local layer", map[string]string{"s.txt": "local\n"})
	h.OpenFrom(1, "ACME-1", base, "shared", "main", "")
	h.OpenFrom(2, "ACME-2", localHead, "shared", "main", mergewindowtest.Repo)
	h.Approve(1, base)
	h.Settle(1, base)
	h.Approve(2, localHead)
	h.Settle(2, localHead)
	snapshot, err := delivery.LoadWindowSnapshot(t.Context(), h.Store.Pool, mergewindowtest.Repo, h.Clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.PullRequests) != 2 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	unknown, local := snapshot.PullRequests[0], snapshot.PullRequests[1]
	if unknown.HeadRef != "" || local.HeadRef != "shared" {
		t.Fatalf("adapter independently selected a different branch: %+v", snapshot.PullRequests)
	}
	if !local.Rank.Known || local.Rank.IssueKey != "ACME-2" || local.Rank.Priority == nil || *local.Rank.Priority != 1 {
		t.Fatalf("selected layer's issue basis = %+v", local.Rank)
	}
}

// A reviewer's later approval overwrites the one a writers-only read returned, and its event
// proves no write access, so until the refresh reads it again the pull request holds an approval
// no writers-only read has returned: #1 is still a subject of the window, with its reviews unread,
// and the head #1 shares with #2 is judged Not judged, never Free on #2's verdict alone; once the
// writers-only read returns the approval the head is Free again. Negative control: a window that
// leaves #1 out while no counted approval stands judges the shared head Free on #2 alone, the
// success GitHub's queue can take #2 on, landing #1's change unjudged.
func TestAReapprovalNoWritersOnlyReadReturnedLeavesItsHeadNotJudged(t *testing.T) {
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Issue("ACME-1", "ACME", 1, "A")
	h.Issue("ACME-2", "ACME", 2, "B")
	base := h.Origin.SHA("main")
	head := h.Commit(base, "shared change", map[string]string{"s.txt": "shared\n"})
	h.Open(1, "ACME-1", head, "one", "main")
	h.Open(2, "ACME-2", head, "two", "main")
	for _, n := range []int{1, 2} {
		h.Approve(n, head)
		h.Settle(n, head)
	}
	judge := func(when string) mergewindow.HeadVerdict {
		t.Helper()
		snapshot, err := delivery.LoadWindowSnapshot(t.Context(), h.Store.Pool, mergewindowtest.Repo, h.Clock.Now())
		if err != nil {
			t.Fatal(err)
		}
		verdicts := mergewindow.Evaluate(snapshot, nil)
		i := slices.IndexFunc(verdicts, func(v mergewindow.HeadVerdict) bool { return v.Head == head })
		if i < 0 {
			t.Fatalf("%s: no verdict of the shared head in %+v", when, verdicts)
		}
		return verdicts[i]
	}
	kinds := func(v mergewindow.HeadVerdict) map[int]mergewindow.VerdictKind {
		kinds := map[int]mergewindow.VerdictKind{}
		for _, p := range v.PullRequests {
			kinds[p.Number] = p.Kind
		}
		return kinds
	}
	if v := judge("approved"); v.Conclusion != "success" || kinds(v)[1] != mergewindow.Free || kinds(v)[2] != mergewindow.Free {
		t.Fatalf("the shared head with both approvals read = %+v, want #1 and #2 Free", v)
	}

	// alice approves #1 again: GitHub holds her new review, and its event overwrites the row the
	// writers-only read wrote; the refresh it wakes has not run yet.
	at := time.Now().UTC().Add(time.Minute)
	h.GitHub.Edit(1, func(p *mergewindowtest.Pull) {
		p.Approvals = []mergewindowtest.Review{{Reviewer: "alice", Commit: head, WriteAccess: true, ID: 99, SubmittedAt: at}}
	})
	h.Deliver(map[string]any{"kind": "review", "action": "submitted", "number": "1", "author": "alice", "review_id": "99",
		"state": "approved", "commit_id": head, "head_sha": head, "submitted_at": at.Format(time.RFC3339Nano)})
	read, err := delivery.ReadWindow(t.Context(), h.Store.Pool, mergewindowtest.Repo)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(read.PullRequests, func(p delivery.WindowPullRequest) bool { return p.Head.Number == 1 })
	if i < 0 {
		t.Fatalf("ReadWindow after the re-approval answered no #1: %+v", read.PullRequests)
	}
	if f := read.PullRequests[i].Facts; f == nil || !slices.Contains(f.Unread, mergewindow.UnreadReviews) {
		t.Fatalf("#1's facts after the re-approval = %+v, want its reviews unread", f)
	}
	if v := judge("re-approved"); v.Conclusion == "success" || kinds(v)[1] != mergewindow.NotJudged {
		t.Fatalf("the shared head after the re-approval = %+v, want #1 Not judged and no success", v)
	}

	if err := delivery.NewWindowReconcile(h.Store.Pool, h.GitHubClient(), h.CI, []string{mergewindowtest.Repo}, nil).Refresh(t.Context()); err != nil {
		t.Fatalf("the writers-only refresh: %v", err)
	}
	if v := judge("read again"); v.Conclusion != "success" || kinds(v)[1] != mergewindow.Free || kinds(v)[2] != mergewindow.Free {
		t.Fatalf("the shared head once the writers-only read returned the approval = %+v, want #1 and #2 Free", v)
	}
}
