package delivery_test

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/deliveryrank"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func databaseNow(t *testing.T, h *mergewindowtest.Harness) time.Time {
	t.Helper()
	var now time.Time
	if err := h.Store.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now
}

func TestWindowSnapshotConsumesSelectedLayer(t *testing.T) {
	t.Parallel()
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
	snapshot, err := delivery.NewAttributor().LoadWindowSnapshot(t.Context(), h.Store.Pool, mergewindowtest.Repo, databaseNow(t, h))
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
	if !local.Rank.Known || local.Rank.IssueKey != "ACME-2" || local.Rank.Ranked.Own.Issue != "ACME-2" || local.Rank.Ranked.Own.Board != "B" ||
		local.Rank.Priority == nil || *local.Rank.Priority != 1 || local.Rank.BoardRank != "B" {
		t.Fatalf("selected layer's issue basis = %+v", local.Rank)
	}
	if got := local.GitHubReadiness; got == nil || got.Head != localHead || got.Base != base || got.Review != "APPROVED" {
		t.Fatalf("selected layer's observation = %+v; want approved at %s on %s", got, localHead, base)
	}
	h.RequestChanges(2, "alice", localHead)
	fresh, err := delivery.NewAttributor().LoadWindowSnapshot(t.Context(), h.Store.Pool, mergewindowtest.Repo, h.Clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got := fresh.PullRequests[1].GitHubReadiness; got == nil || got.Head != localHead || got.Base != base || got.Review != "CHANGES_REQUESTED" {
		t.Fatalf("fresh review decision at the same head = %+v; want changes requested at %s on %s", got, localHead, base)
	}
}

// The window's fork fact reaches the snapshot the merge bot judges (mergebot.Ready): a pull
// request whose head branch is in a fork is CrossRepository, one from a branch of the repository
// is not.
func TestWindowSnapshotCarriesTheForkFact(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Issue("ACME-1", "ACME", 1, "A")
	base := h.Origin.SHA("main")
	own := h.Commit(base, "own branch", map[string]string{"o.txt": "own\n"})
	forked := h.Commit(base, "fork branch", map[string]string{"f.txt": "fork\n"})
	h.OpenFrom(1, "ACME-1", own, "own", "main", mergewindowtest.Repo)
	h.OpenFrom(2, "", forked, "fork-branch", "main", "fork/r")
	h.Approve(1, own)
	h.Settle(1, own)
	h.Approve(2, forked)
	h.Settle(2, forked)
	snapshot, err := delivery.NewAttributor().LoadWindowSnapshot(t.Context(), h.Store.Pool, mergewindowtest.Repo, databaseNow(t, h))
	if err != nil {
		t.Fatal(err)
	}
	cross := map[int]bool{}
	for _, pr := range snapshot.PullRequests {
		cross[pr.Number] = pr.CrossRepository
	}
	if want := map[int]bool{1: false, 2: true}; !maps.Equal(cross, want) {
		t.Fatalf("CrossRepository by number = %v, want %v", cross, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestWindowOnlyReadyPullRequestsHoldConflictingWork(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, status string
		push         bool
		want, title  string
	}{
		{name: "active and approved at the head", status: "todo", want: "failure", title: "Held by #2"},
		{name: "backlog and approved only before the push", status: "backlog", push: true, want: "success"},
		{name: "backlog even with approval at the head", status: "backlog", want: "success"},
		{name: "active but approved only before the push", status: "todo", push: true, want: "success"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := mergewindowtest.NewHarness(t, storetest.Open(t))
			h.Issue("ACME-1", "ACME", 1, "0050")
			h.Issue("ACME-2", "ACME", 1, "0010")
			h.Exec(`update issues set status = $1 where key = 'ACME-2'`, row.status)
			base := h.Origin.SHA("main")
			low := h.Commit(base, "lower-ranked edit", map[string]string{"s.txt": "low\n"})
			high := h.Commit(base, "higher-ranked edit", map[string]string{"s.txt": "high\n"})
			h.Open(1, "ACME-1", low, "low", "main")
			h.Open(2, "ACME-2", high, "high", "main")
			h.Approve(1, low)
			h.Approve(2, high)
			if row.push {
				high = h.Commit(high, "unreviewed edit", map[string]string{"s.txt": "changed high\n"})
				h.GitHub.Edit(2, func(p *mergewindowtest.Pull) { p.ReviewDecision = "REVIEW_REQUIRED" })
				h.Push(2, high)
			}
			h.Settle(1, low)
			h.Settle(2, high)
			h.Pass()
			got, ok := h.GitHub.LatestCheckRun(low)
			if !ok || got.Conclusion != row.want || row.title != "" && got.Title != row.title {
				t.Fatalf("lower-ranked head's merge-window check = %q %q (posted: %t), want %q %q", got.Conclusion, got.Title, ok, row.want, row.title)
			}
		})
	}
}

func TestWindowSnapshotReadsEachEffectiveRankAcrossProjects(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Issue("OTHER-10", "OTHER", -1, "0010")
	h.Issue("BETA-95", "BETA", -1, "0095")
	h.Issue("ACME-90", "ACME", -1, "0090")
	h.Issue("ACME-50", "ACME", -1, "0050")
	h.Issue("OTHER-1", "OTHER", -1, "0001")
	h.Issue("ACME-60", "ACME", -1, "0060")
	h.Issue("ACME-70", "ACME", -1, "0070")
	h.BlockedBy("OTHER-10", "BETA-95")
	h.BlockedBy("BETA-95", "ACME-90")
	h.BlockedBy("OTHER-1", "ACME-60")
	h.Done("OTHER-1")
	h.Dependents("ACME-70", "FAN", deliveryrank.MaxClosure+1)
	base := h.Origin.SHA("main")
	for n, issue := range map[int]string{1: "ACME-90", 2: "ACME-50", 3: "ACME-60", 4: "ACME-70"} {
		head := h.Commit(base, issue, map[string]string{issue + ".txt": issue + "\n"})
		h.Open(n, issue, head, issue, "main")
		h.ApproveUnread(n, head)
	}
	h.Refresh()
	snapshot, err := delivery.NewAttributor().LoadWindowSnapshot(t.Context(), h.Store.Pool, mergewindowtest.Repo, databaseNow(t, h))
	if err != nil {
		t.Fatal(err)
	}
	ranks := map[int]mergewindow.DeliveryRank{}
	for _, p := range snapshot.PullRequests {
		ranks[p.Number] = p.Rank
	}
	for n, want := range map[int][2]string{1: {"ACME-90", "OTHER-10"}, 2: {"ACME-50", "ACME-50"}, 3: {"ACME-60", "ACME-60"}} {
		if r := ranks[n]; !r.Known || !r.HasIssue || r.IssueKey != want[0] || r.Ranked.Own.Issue != want[0] || r.Ranked.Effective.Issue != want[1] {
			t.Fatalf("#%d's rank = %+v; want %s at the effective rank of %s", n, r, want[0], want[1])
		}
	}
	if r := ranks[1]; r.Project != "ACME" || r.Ranked.Effective.Project != "OTHER" || r.Ranked.Effective.Board != "0010" {
		t.Fatalf("#1's rank = %+v; want ACME's issue at OTHER-10's board rank 0010", r)
	}
	if r := ranks[4]; r.Known || r.Unread != "the delivery rank of the Dispatch issue of #4 (the dependency closure exceeds the delivery rank issue limit)" {
		t.Fatalf("#4's rank = %+v; want it unread, naming #4 and the closure's bound and no issue key", r)
	}
}

func TestWindowSnapshotCarriesTheQueueHead(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Issue("ACME-1", "ACME", 1, "A")
	base := h.Origin.SHA("main")
	headA := h.Commit(base, "head A", map[string]string{"s.txt": "a\n"})
	headB := h.Commit(headA, "head B", map[string]string{"s.txt": "b\n"})
	h.Open(1, "ACME-1", headA, "b1", "main")
	h.Enqueue(1)
	h.Deliver(map[string]any{
		"kind": "pr", "action": "synchronize", "number": "1",
		"head_sha": headB, "head_ref": "b1", "base_ref": "main",
		"draft": "false", "issue_key": "ACME-1", "title": "feat: pull request 1",
		"head_repo": mergewindowtest.Repo,
	})
	snapshot, err := delivery.NewAttributor().LoadWindowSnapshot(t.Context(), h.Store.Pool, mergewindowtest.Repo, databaseNow(t, h))
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.PullRequests) != 1 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	pr := snapshot.PullRequests[0]
	if pr.Head != headB || pr.QueueHead != headA || !slices.Contains(pr.Unread, mergewindow.UnreadQueue) {
		t.Fatalf("pr = %+v; want Head=%s QueueHead=%s Unread containing %q", pr, headB, headA, mergewindow.UnreadQueue)
	}
}
