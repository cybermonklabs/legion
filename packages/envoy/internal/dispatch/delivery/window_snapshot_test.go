package delivery_test

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
	if len(local.Approvals) != 1 || local.Approvals[0].ReviewID != 2 {
		t.Fatalf("selected layer's raw approval = %+v, want stored review ID 2", local.Approvals)
	}
	h.Approve(2, localHead)
	fresh, err := delivery.NewAttributor().LoadWindowSnapshot(t.Context(), h.Store.Pool, mergewindowtest.Repo, h.Clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got := fresh.PullRequests[1].Approvals; len(got) != 1 || got[0].ReviewID != 3 || got[0].Commit != localHead {
		t.Fatalf("fresh approval at the same head = %+v, want stored review ID 3", got)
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

func TestWindowSnapshotCarriesPriorityAndRanksByTheBoardAlone(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Issue("ACME-1", "ACME", 0, "0050")
	h.Issue("ACME-2", "ACME", 3, "0010")
	base := h.Origin.SHA("main")
	heads := map[int]string{}
	for n, issue := range map[int]string{1: "ACME-1", 2: "ACME-2"} {
		heads[n] = h.Commit(base, issue+" edits s", map[string]string{"s.txt": issue + "\n"})
		h.Open(n, issue, heads[n], fmt.Sprintf("b%d", n), "main")
		h.Approve(n, heads[n])
		h.Settle(n, heads[n])
	}
	snapshot, err := delivery.NewAttributor().LoadWindowSnapshot(t.Context(), h.Store.Pool, mergewindowtest.Repo, databaseNow(t, h))
	if err != nil {
		t.Fatal(err)
	}
	ranks := map[int]mergewindow.DeliveryRank{}
	for _, p := range snapshot.PullRequests {
		ranks[p.Number] = p.Rank
	}
	for n, want := range map[int]struct {
		priority int
		board    string
	}{1: {0, "0050"}, 2: {3, "0010"}} {
		if r := ranks[n]; !r.Known || r.Priority == nil || *r.Priority != want.priority || r.BoardRank != want.board {
			t.Fatalf("#%d's rank = %+v; want it known, carrying P%d and board rank %s", n, r, want.priority, want.board)
		}
	}
	if got := mergewindow.CompareRank(ranks[2], ranks[1]); got != mergewindow.Above {
		t.Fatalf("CompareRank(#2, #1) = %v; want the P3 issue higher on the board above the P0 one", got)
	}
	answers := mergewindow.Answers{}
	for _, q := range mergewindow.Needed(snapshot) {
		answers[mergewindow.ConflictKey{Base: snapshot.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = conflicts.Answer{
			Question: q, Verdict: conflicts.VerdictConflict, Files: []string{"s.txt"}, Method: conflicts.MethodVersion}
	}
	got := map[string]string{}
	for _, v := range mergewindow.Evaluate(snapshot, answers).Heads {
		got[v.Head] = v.Conclusion + " " + v.Title
	}
	want := map[string]string{
		heads[1]: "failure Held by #2",
		heads[2]: "success No ready pull request of higher delivery rank conflicts with #2",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("verdicts = %v; want %v", got, want)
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
	for _, schema := range []string{"retained", "removed"} {
		t.Run(schema, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			if schema == "removed" {
				if _, err := database.Pool.Exec(t.Context(), `update search_upkeep_state
					set marking = true, activated_at = now() where id`); err != nil {
					t.Fatalf("record activation before the removal fixture: %v", err)
				}
				if _, err := database.Pool.Exec(t.Context(), kepttriggers.DropSQL); err != nil {
					t.Fatalf("remove the legacy objects: %v", err)
				}
				if standing, err := store.RetiredUpkeepStanding(t.Context(), database.Pool); err != nil || len(standing) != 0 {
					t.Fatalf("the full removal fixture retains %q (%v)", standing, err)
				}
			}
			var switched bool
			if err := database.Pool.QueryRow(t.Context(), `select public.search_upkeep_has_switched()`).Scan(&switched); err != nil || switched != (schema == "removed") {
				t.Fatalf("%s fixture's permanent switch = %t (%v)", schema, switched, err)
			}
			const triggerStates = `select coalesce(string_agg(tgname || ':' || tgenabled::text, ',' order by tgname), '')
				from pg_catalog.pg_trigger where tgrelid = 'public.issues'::regclass
					and tgname in ('issues_embeddings_enqueue', 'search_coverage_issues_rows')`
			var before string
			if err := database.Pool.QueryRow(t.Context(), triggerStates).Scan(&before); err != nil {
				t.Fatal(err)
			}
			wantTriggers := "issues_embeddings_enqueue:O,search_coverage_issues_rows:O"
			if schema == "removed" {
				wantTriggers = ""
			}
			if before != wantTriggers {
				t.Fatalf("%s fixture's legacy issue triggers = %q, want %q", schema, before, wantTriggers)
			}
			h := mergewindowtest.NewHarness(t, database)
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
			var after string
			if err := database.Pool.QueryRow(t.Context(), triggerStates).Scan(&after); err != nil || after != before {
				t.Fatalf("the bulk fixture changed legacy trigger states from %q to %q (%v)", before, after, err)
			}
			var bulkEmbeddings int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from embeddings
				where kind = 'issue' and id like 'FAN-%'`).Scan(&bulkEmbeddings); err != nil || bulkEmbeddings != 0 {
				t.Fatalf("the bulk fixture wrote %d legacy issue embeddings, want none (%v)", bulkEmbeddings, err)
			}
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
		})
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

// If this test fails because it is brittle, delete it.
func TestTheSnapshotHoldsAPullRequestWithAPendingQueueMove(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Issue("ACME-1", "ACME", 1, "0020")
	h.Issue("ACME-2", "ACME", 3, "0040")
	h.Issue("ACME-3", "ACME", 1, "0021")
	base := h.Origin.SHA("main")
	head1 := h.Commit(base, "head 1", map[string]string{"s.txt": "one\n"})
	head2 := h.Commit(base, "head 2", map[string]string{"s.txt": "two\n"})
	head3 := h.Commit(base, "head 3", map[string]string{"t.txt": "three\n"})
	h.Open(1, "ACME-1", head1, "b1", "main")
	h.Approve(1, head1)
	h.Settle(1, head1)
	h.Open(3, "ACME-3", head3, "b3", "main")
	h.Approve(3, head3)
	h.Settle(3, head3)
	h.Open(2, "ACME-2", head2, "b2", "main")
	h.GitHub.Edit(2, func(p *mergewindowtest.Pull) { p.Queued = true })
	h.Deliver(map[string]any{
		"kind": "pr", "action": "enqueued", "number": "2",
		"head_sha": head2, "head_ref": "b2", "base_ref": "main",
		"draft": "false", "issue_key": "ACME-2", "title": "feat: pull request 2",
		"head_repo": mergewindowtest.Repo,
	})
	snapshot, err := delivery.NewAttributor().LoadWindowSnapshot(t.Context(), h.Store.Pool, mergewindowtest.Repo, databaseNow(t, h))
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 2 })
	if at < 0 {
		t.Fatalf("#2 is not in the snapshot: %+v", snapshot.PullRequests)
	}
	if pr := snapshot.PullRequests[at]; pr.Queued || len(pr.Approvals) != 0 || !slices.Contains(pr.Unread, mergewindow.UnreadQueue) {
		t.Fatalf("#2 = %+v; want Queued false, no approvals and Unread containing %q", pr, mergewindow.UnreadQueue)
	}
	needed := mergewindow.Needed(snapshot)
	conflicting := conflicts.Question{Head: head1, Protected: head2}
	for _, want := range []conflicts.Question{conflicting, {Head: head3, Protected: head2}} {
		if !slices.Contains(needed, want) {
			t.Fatalf("Needed = %+v; want it to ask %+v", needed, want)
		}
	}
	answers := mergewindow.Answers{}
	for _, q := range needed {
		answer := conflicts.Answer{Question: q, Verdict: conflicts.VerdictClean, Files: []string{}, Method: conflicts.MethodVersion}
		if q == conflicting {
			answer.Verdict, answer.Files = conflicts.VerdictConflict, []string{"s.txt"}
		}
		answers[mergewindow.ConflictKey{Base: snapshot.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = answer
	}
	verdicts := mergewindow.Evaluate(snapshot, answers).Heads
	for _, want := range []mergewindow.HeadVerdict{
		{Head: head1, Conclusion: "failure", Title: "Not judged: the queue of #2"},
		{Head: head3, Conclusion: "success", Title: "No ready pull request of higher delivery rank conflicts with #3"},
	} {
		k := slices.IndexFunc(verdicts, func(v mergewindow.HeadVerdict) bool { return v.Head == want.Head })
		if k < 0 || verdicts[k].Conclusion != want.Conclusion || verdicts[k].Title != want.Title {
			t.Fatalf("verdicts = %+v; want %s at %s titled %q", verdicts, want.Conclusion, want.Head, want.Title)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAReapprovalNoWritersOnlyReadReturnedLeavesItsHeadNotJudged(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Issue("ACME-1", "ACME", 1, "A")
	h.Issue("ACME-2", "ACME", 2, "C")
	h.Issue("ACME-3", "ACME", 1, "B")
	base := h.Origin.SHA("main")
	head := h.Commit(base, "shared change", map[string]string{"s.txt": "shared\n"})
	lower := h.Commit(base, "lower change", map[string]string{"s.txt": "lower\n"})
	h.Open(1, "ACME-1", head, "one", "main")
	h.Open(2, "ACME-2", head, "two", "main")
	for _, n := range []int{1, 2} {
		h.Approve(n, head)
		h.Settle(n, head)
	}
	judge := func(when string) mergewindow.HeadVerdict {
		t.Helper()
		snapshot, err := delivery.NewAttributor().LoadWindowSnapshot(t.Context(), h.Store.Pool, mergewindowtest.Repo, h.Clock.Now())
		if err != nil {
			t.Fatal(err)
		}
		answers := mergewindow.Answers{}
		for _, q := range mergewindow.Needed(snapshot) {
			answers[mergewindow.ConflictKey{Base: snapshot.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = conflicts.Answer{
				Question: q, Verdict: conflicts.VerdictConflict, Files: []string{"s.txt"}, Method: conflicts.MethodVersion}
		}
		verdicts := mergewindow.Evaluate(snapshot, answers).Heads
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
	refresh := func(when string) {
		t.Helper()
		if err := delivery.NewWindowReconcile(h.Store.Pool, h.GitHubClient(), h.CI, []string{mergewindowtest.Repo}, nil).Refresh(t.Context()); err != nil {
			t.Fatalf("%s: the writers-only refresh: %v", when, err)
		}
	}
	posted := func(when, at, conclusion, title string) {
		t.Helper()
		h.Pass()
		run, ok := h.GitHub.LatestCheckRun(at)
		if !ok || run.Conclusion != conclusion || run.Title != title {
			t.Fatalf("%s: the window's run at %s = %+v (posted %t), want %s %q", when, at, run, ok, conclusion, title)
		}
	}
	if v := judge("approved"); v.Conclusion != "success" || kinds(v)[1] != mergewindow.Free || kinds(v)[2] != mergewindow.Free {
		t.Fatalf("the shared head with both approvals read = %+v, want #1 and #2 Free", v)
	}

	nonWriterAt := time.Now().UTC()
	h.GitHub.Edit(1, func(p *mergewindowtest.Pull) {
		review := mergewindowtest.Review{Reviewer: "mallory", Commit: head, ID: 98, SubmittedAt: nonWriterAt}
		p.Approvals = append(slices.Clone(p.Approvals), review)
	})
	h.Deliver(map[string]any{"kind": "review", "action": "submitted", "number": "1", "author": "mallory", "review_id": "98",
		"state": "approved", "commit_id": head, "head_sha": head, "submitted_at": nonWriterAt.Format(time.RFC3339Nano)})
	if v := judge("approved by a non-writer"); v.Conclusion != "failure" || v.Title != "Not judged: the reviews of #1" || kinds(v)[1] != mergewindow.NotJudged {
		t.Fatalf("the shared head with a non-writer's approval of #1 not read = %+v, want it and #1 Not judged on #1's reviews", v)
	}
	refresh("the non-writer's approval")
	if v := judge("the non-writer's approval left out"); v.Conclusion != "success" || kinds(v)[1] != mergewindow.Free || kinds(v)[2] != mergewindow.Free {
		t.Fatalf("the shared head once the writers-only read left the non-writer's approval out = %+v, want #1 and #2 Free on alice's", v)
	}

	h.Open(3, "ACME-3", lower, "three", "main")
	h.Approve(3, lower)
	h.Settle(3, lower)
	posted("#3 beside a ready #1", lower, "failure", "Held by #1")

	at := time.Now().UTC().Add(time.Minute)
	h.GitHub.Edit(1, func(p *mergewindowtest.Pull) {
		review := mergewindowtest.Review{Reviewer: "alice", Commit: head, WriteAccess: true, ID: 99, SubmittedAt: at}
		p.Approvals = []mergewindowtest.Review{review}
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
	posted("#3 while #1's re-approval is not read", lower, "failure", "Not judged: the reviews of #1")

	refresh("the re-approval")
	if v := judge("read again"); v.Conclusion != "success" || kinds(v)[1] != mergewindow.Free || kinds(v)[2] != mergewindow.Free {
		t.Fatalf("the shared head once the writers-only read returned the approval = %+v, want #1 and #2 Free", v)
	}
	posted("#3 once #1's re-approval is read", lower, "failure", "Held by #1")
}
