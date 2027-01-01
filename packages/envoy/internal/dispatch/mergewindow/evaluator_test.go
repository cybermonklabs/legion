package mergewindow_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// freeTitle is the title of a pass of pull request n.
func freeTitle(n int) string {
	return fmt.Sprintf("No ready pull request of higher delivery rank conflicts with #%d", n)
}

// write is one create or patch a test expects: its method, its head, and for a create its
// conclusion and title, and for a patch the title it gives the run where the test names one.
type write struct{ method, head, conclusion, title string }

func create(head, conclusion, title string) write {
	return write{http.MethodPost, head, conclusion, title}
}
func patch(head string) write { return write{method: http.MethodPatch, head: head} }

// retitle is a patch that gives the run at head title.
func retitle(head, title string) write {
	return write{method: http.MethodPatch, head: head, title: title}
}

// writes reads what the harness's GitHub took since the last read.
type writes struct {
	h    *mergewindowtest.Harness
	seen int
}

// since is every create and patch since the last call.
func (w *writes) since() []mergewindowtest.PostedCheckRun {
	posted := w.h.Posted()
	fresh := posted[w.seen:]
	w.seen = len(posted)
	return fresh
}

// require fails the test unless the creates and patches since the last read are exactly want,
// in any order, and each patch of want that names a title gave the run that title.
func (w *writes) require(t *testing.T, step string, want ...write) []mergewindowtest.PostedCheckRun {
	t.Helper()
	got := w.since()
	render := func(m, head, conclusion, title string) string {
		if m == http.MethodPatch {
			return "PATCH " + head
		}
		return strings.Join([]string{m, head, conclusion, title}, " ")
	}
	var gotLines, wantLines []string
	for _, p := range got {
		gotLines = append(gotLines, render(p.Method, p.Head, p.Conclusion, p.Title))
	}
	for _, p := range want {
		wantLines = append(wantLines, render(p.method, p.head, p.conclusion, p.title))
	}
	slices.Sort(gotLines)
	slices.Sort(wantLines)
	if !slices.Equal(gotLines, wantLines) {
		var summaries strings.Builder
		for _, p := range got {
			fmt.Fprintf(&summaries, "\n%s %s:\n%s", p.Method, p.Head, p.Summary)
		}
		t.Fatalf("%s: wrote\n  %s\nwant\n  %s%s", step, strings.Join(gotLines, "\n  "), strings.Join(wantLines, "\n  "), summaries.String())
	}
	for _, p := range want {
		if p.method != http.MethodPatch || p.title == "" {
			continue
		}
		if k := slices.IndexFunc(got, func(g mergewindowtest.PostedCheckRun) bool { return g.Method == http.MethodPatch && g.Head == p.head }); got[k].Title != p.title {
			t.Fatalf("%s: patched the run at %s to %q, want %q", step, p.head, got[k].Title, p.title)
		}
	}
	return got
}

// pair is the harness with pull request #1 (P, issue ACME-1 at board rank 0035) and #2 (Q, issue
// ACME-2 at board rank 0020, above P's), whose changes conflict in s.txt, each opened on main with
// its checks settled clean; P is approved at its head and Q is not.
type pair struct {
	h          *mergewindowtest.Harness
	base, p, q string
	w          *writes
}

func newPair(t *testing.T) *pair { return newPairWith(t, "s.txt", true) }

// newPairWith is newPair with P's change to pFile, which conflicts with Q's only where it is
// s.txt, and with Q's checks settled only where settleQ says so.
func newPairWith(t *testing.T, pFile string, settleQ bool) *pair {
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	base := h.Origin.SHA("main")
	x := &pair{h: h, base: base, w: &writes{h: h}}
	x.p = h.Commit(base, "p edits "+pFile, map[string]string{pFile: "p\n"})
	x.q = h.Commit(base, "q edits s", map[string]string{"s.txt": "q\n"})
	h.Issue("ACME-1", "ACME", 2, "0035")
	h.Issue("ACME-2", "ACME", 1, "0020")
	h.Open(1, "ACME-1", x.p, "b1", "main")
	h.Approve(1, x.p)
	h.Settle(1, x.p)
	h.Open(2, "ACME-2", x.q, "b2", "main")
	if settleQ {
		h.Settle(2, x.q)
	}
	return x
}

func TestRankFollowsGitHubReviewAtTheNewHeadAndBase(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	for _, row := range []struct {
		name, wantConclusion, wantTitle string
		edit                            bool
		resolve                         bool
	}{
		{name: "only merges of main", wantConclusion: "failure", wantTitle: "Held by #2"},
		{name: "merge of main with a conflict resolution", resolve: true, wantConclusion: "failure", wantTitle: "Held by #2"},
		{name: "ordinary commit after a merge of main", edit: true, wantConclusion: "success", wantTitle: freeTitle(1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			x := newPair(t)
			h := x.h
			approved := x.q
			if row.resolve {
				approved = h.Commit(approved, "branch changes a second file", map[string]string{"main-only.txt": "branch\n"})
				h.Push(2, approved)
				h.Settle(2, approved)
			}
			h.Approve(2, approved)
			h.Pass()
			x.w.require(t, "approval at the current head", create(x.p, "failure", "Held by #2"), create(approved, "success", freeTitle(2)))
			main2 := h.Commit(x.base, "main advances", map[string]string{"main-only.txt": "main\n"})
			h.PushMain(x.base, main2)
			var head string
			if row.resolve {
				head = mergeWithEdits(t, h.Origin, h.Work(), approved, map[string]string{"main-only.txt": "resolved\n"}, "merge main with resolution", approved, main2)
			} else {
				head = mergeOn(t, h.Origin, h.Work(), approved, main2, "merge main")
			}
			if row.edit {
				head = h.Commit(head, "add unreviewed work", map[string]string{"unreviewed.txt": "new work\n"})
			}
			h.Push(2, head)
			h.Settle(2, head)
			if row.edit {
				h.GitHub.Edit(2, func(p *mergewindowtest.Pull) { p.ReviewDecision = "REVIEW_REQUIRED" })
			}
			h.ReadGitHubSweep()
			h.Pass()
			got, ok := h.GitHub.LatestCheckRun(x.p)
			if !ok || got.Conclusion != row.wantConclusion || got.Title != row.wantTitle {
				t.Errorf("lower-ranked check = %q %q (posted: %t), want %q %q", got.Conclusion, got.Title, ok, row.wantConclusion, row.wantTitle)
			}
		})
	}
}

func TestEventsRecomputeTouchedVerdicts(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newPair(t)
	h, w := x.h, x.w
	h.Pass()
	w.require(t, "start", create(x.p, "success", freeTitle(1)))

	h.Approve(2, x.q)
	h.Pass()
	w.require(t, "1. Q's approval at its head", create(x.p, "failure", "Held by #2"), create(x.q, "success", freeTitle(2)))

	q2 := h.Commit(x.q, "q edits s again", map[string]string{"s.txt": "q2\n"})
	h.Push(2, q2)
	h.Settle(2, q2)
	h.Pass()
	w.require(t, "2. GitHub still approves Q after its push", create(q2, "success", freeTitle(2)))

	h.Approve(2, q2)
	h.Pass()
	w.require(t, "3. Q approved again without a readiness change")

	// P stays held: its run's summary names Q's place in the queue, so only that patch is written.
	// Q still passes, so its run takes the queued title as a patch. The queue read that answers
	// the move reports Q's merge group too, which gets its own success.
	group := h.Enqueue(2)
	h.Pass()
	w.require(t, "4. Q enqueued", patch(x.p), retitle(q2, queuedTitle(2)),
		create(group, "success", mergeGroupTitle))

	h.Dequeue(2)
	h.Dismiss(2)
	h.Pass()
	w.require(t, "5. Q dequeued, its approval dismissed", create(x.p, "success", freeTitle(1)))

	h.Approve(2, q2)
	h.Pass()
	w.require(t, "6. Q approved again", create(x.p, "failure", "Held by #2"), retitle(q2, freeTitle(2)))
	h.Issue("ACME-2", "ACME", 1, "0040")
	h.Pass()
	// Q, now ranked below P, is held by P in its turn.
	w.require(t, "6. Q's issue moves below P's on the board", create(x.p, "success", freeTitle(1)), create(q2, "failure", "Held by #1"))

	h.Issue("ACME-2", "ACME", 1, "0020")
	h.Pass()
	w.require(t, "7. Q's issue back above P's", create(x.p, "failure", "Held by #2"), create(q2, "success", freeTitle(2)))
	// Main takes P's own change to s.txt, so landing P lands nothing Q does not already meet. Q's
	// own edit of s.txt now conflicts with main's, as Dispatch's git worker answers, so Q frees P,
	// and Q's run only takes the summary of a conflict with main, which GitHub holds.
	main2 := h.Commit(x.base, "main takes p's s", map[string]string{"s.txt": "p\n"})
	h.PushMain(x.base, main2)
	h.ReadGitHubSweep()
	refreshed := h.Pass()
	w.require(t, "7. a push to main where the conflict is gone", create(x.p, "success", freeTitle(1)), patch(q2))
	// P's run shows, as information only, its conflict with Q as last read, at the old main. The
	// refresh after publication reads it again at the new main, where main already holds P's change,
	// and asks for a pass, which drops that line.
	if !refreshed.After(h.Clock.Now()) {
		t.Fatalf("setup: the pass after the push to main asks for its next pass at %v, not after now (%v)", refreshed, h.Clock.Now())
	}
	h.Clock.Advance(refreshed.Sub(h.Clock.Now()))
	h.Pass()
	w.require(t, "7. the information read again at the new main", patch(x.p))

	r := h.Commit(x.base, "r adds a file", map[string]string{"r.txt": "r\n"})
	h.Issue("ACME-3", "ACME", 2, "0039")
	h.Open(3, "ACME-3", r, "b3", "main")
	h.Settle(3, r)
	h.Approve(3, r)
	h.Pass()
	w.require(t, "8. an unrelated approval", create(r, "success", freeTitle(3)))
}

func TestReconcileFindsALostEvent(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newPair(t)
	h, w := x.h, x.w
	h.Pass()
	w.require(t, "before the reconcile, no approval of Q is known", create(x.p, "success", freeTitle(1)))
	h.GitHub.Edit(2, func(p *mergewindowtest.Pull) { p.ReviewDecision = "APPROVED" })
	h.Reconcile()
	h.Pass()
	w.require(t, "after the reconcile", create(x.p, "failure", "Held by #2"), create(x.q, "success", freeTitle(2)))
}

// P names a priority in its title, its branch and its label, and its issue is below Q's on the
// board: it is held by Q, as any issue below Q's would be.
func TestNoSignalPasses(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	w := &writes{h: h}
	base := h.Origin.SHA("main")
	p := h.Commit(base, "p edits s", map[string]string{"s.txt": "p\n"})
	q := h.Commit(base, "q edits s", map[string]string{"s.txt": "q\n"})
	h.Issue("ACME-1", "ACME", 3, "0045")
	h.Issue("ACME-2", "ACME", 1, "0020")
	h.Open(1, "ACME-1", p, "priority/hotfix", "main")
	h.Retitle(1, "[P0] priority hotfix", "priority")
	h.Approve(1, p)
	h.Settle(1, p)
	h.Open(2, "ACME-2", q, "b2", "main")
	h.Approve(2, q)
	h.Settle(2, q)
	h.GitHub.Edit(1, func(p *mergewindowtest.Pull) {
		p.Title, p.Labels = "[P0] priority hotfix", []string{"priority"}
	})
	h.Reconcile()
	h.Pass()
	w.require(t, "a pull request that names a priority everywhere but Dispatch", create(p, "failure", "Held by #2"), create(q, "success", freeTitle(2)))
}

func TestASummaryChangePatchesTheRun(t *testing.T) {
	t.Parallel()
	x := newPair(t)
	h, w := x.h, x.w
	x.p = h.Commit(x.p, "P adds a second file", map[string]string{"other.txt": "p\n"})
	h.Push(1, x.p)
	h.Settle(1, x.p)
	h.Approve(2, x.q)
	h.Pass()
	first := w.require(t, "P held by Q", create(x.p, "failure", "Held by #2"), create(x.q, "success", freeTitle(2)))
	q2 := h.Commit(x.q, "Q also adds the second file", map[string]string{"other.txt": "q\n"})
	h.Push(2, q2)
	h.Settle(2, q2)
	h.Approve(2, q2)
	h.Pass()
	got := w.require(t, "Q at a new head conflicts in two files", patch(x.p), create(q2, "success", freeTitle(2)))
	held := first[slices.IndexFunc(first, func(p mergewindowtest.PostedCheckRun) bool { return p.Head == x.p })]
	patched := got[slices.IndexFunc(got, func(p mergewindowtest.PostedCheckRun) bool { return p.Head == x.p })]
	if patched.ID != held.ID || patched.Title != "Held by #2" ||
		strings.Contains(held.Summary, "other.txt") || !strings.Contains(patched.Summary, "other.txt") {
		t.Fatalf("the patch = %+v; want run %d, still Held by #2, adding the conflict in other.txt", patched, held.ID)
	}
}

func TestPostsAreBoundedPerPass(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Clock = clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
	h.Evaluator.Clock = h.Clock
	w := &writes{h: h}
	h.Evaluator.Worker = cleanWorker(t, conflicts.MethodVersion)
	// 61 pull requests with no issue, of equal rank, so no conflict question is asked. One refresh
	// reads all 61 approvals, as one wake of the reconcile's runner reads every approval the events
	// before it left due, so the state the first pass reads is the one a refresh after each approval
	// leaves, at one refresh's cost instead of 61.
	for n := 1; n <= 61; n++ {
		head := fmt.Sprintf("%040x", n)
		h.Open(n, "", head, fmt.Sprintf("b%d", n), "main")
		h.ApproveUnread(n, head)
		h.Settle(n, head)
	}
	h.Refresh()
	before := h.Clock.Now()
	due := h.Pass()
	if got := len(w.since()); got != 60 {
		t.Fatalf("the first pass wrote %d check runs, want 60", got)
	}
	if want := before.Add(time.Minute); !due.Equal(want) {
		t.Fatalf("the first pass is due again at %v, want exactly %v", due, want)
	}
	h.Pass()
	if got := len(w.since()); got != 0 {
		t.Fatalf("a pass inside the same minute wrote %d check runs, want none", got)
	}
	h.Clock.Set(due.Add(-time.Nanosecond))
	if next := h.Pass(); !next.Equal(due) {
		t.Fatalf("just before the minute boundary the retry = %v, want %v", next, due)
	}
	if got := len(w.since()); got != 0 || h.GitHub.Attempts() != 60 {
		t.Fatalf("just before the minute boundary wrote %d runs, attempted %d, want 0 and 60", got, h.GitHub.Attempts())
	}
	h.Clock.Set(due)
	h.Pass()
	if got := w.since(); len(got) != 1 || got[0].Head != fmt.Sprintf("%040x", 61) || h.GitHub.Attempts() != 61 {
		t.Fatalf("at the minute boundary posted %+v, attempted %d, want the 61st head and 61 attempts", got, h.GitHub.Attempts())
	}
}

// Past the hourly cap, a pass posts the successes by delivery rank first and then the holds that
// revoke no pass, never more than the hour leaves. #5 and #6 have no Dispatch issue and change
// s.txt, as #1 does, so #1 holds both, though neither had a run to revoke; #1 to #4 change files of
// their own and are at places 10 to 40 on the board, ranked in the reverse of their heads' order,
// which is the order Evaluate answers and the order a pass without ranks posts in. With four posts
// left in the hour, the pass posts places 10 to 40, and the pass an hour later the two holds.
// Negative controls: posting the successes in that arrival order posts place 40 first; posting
// failures first posts the two holds first. Either fails the test.
// Its rows leave one or two posts in the hour for two merge groups, the front one at queue
// position 1 and the back one at 2, beside an ordinary success and a failure where a row has them:
// one post goes to the front group before the back group, the ordinary success and the failure;
// two posts go to the front group and then the back group.
func TestEvaluatorPostOrderWithinTheHourlyCap(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	w := &writes{h: h}
	base := h.Origin.SHA("main")
	heads := make([]string, 7)
	for n := 1; n <= 6; n++ {
		file := fmt.Sprintf("f%d.txt", n)
		if n == 1 || n >= 5 {
			file = "s.txt"
		}
		heads[n] = h.Commit(base, fmt.Sprintf("#%d edits %s", n, file), map[string]string{file: fmt.Sprintf("%d\n", n)})
	}
	// ranked is #1 to #4 from place 10 to place 40 on the board: the reverse of their heads' order.
	ranked := []int{1, 2, 3, 4}
	slices.SortFunc(ranked, func(a, b int) int { return strings.Compare(heads[b], heads[a]) })
	place := map[int]int{}
	for k, n := range ranked {
		place[n] = 10 * (k + 1)
	}
	for n := 1; n <= 6; n++ {
		issue := ""
		if n <= 4 {
			issue = fmt.Sprintf("ACME-%d", n)
			h.Issue(issue, "ACME", 2, fmt.Sprintf("%04d", place[n]))
		}
		h.Open(n, issue, heads[n], fmt.Sprintf("b%d", n), "main")
		h.Approve(n, heads[n])
		h.Settle(n, heads[n])
	}
	if _, err := h.Store.Pool.Exec(t.Context(), `insert into merge_window_post_attempts (installation, attempted_at)
		select 'installation:1', $1 from generate_series(1, $2)`, h.Clock.Now().Add(-30*time.Minute), mergewindow.PostsPerHour-4); err != nil {
		t.Fatalf("spend all but four of the hour's posts: %v", err)
	}
	render := func(posted []mergewindowtest.PostedCheckRun) []string {
		var lines []string
		for _, p := range posted {
			lines = append(lines, p.Conclusion+" "+p.Head+" "+p.Title)
		}
		return lines
	}
	h.Pass()
	first := w.since()
	if len(first) != 4 {
		t.Fatalf("the pass with four posts left in the hour posted %d:\n%s", len(first), strings.Join(render(first), "\n"))
	}
	for k, n := range ranked {
		if p := first[k]; p.Head != heads[n] || p.Conclusion != "success" {
			t.Fatalf("post %d of the pass is %s %s, want #%d (place %d)'s success:\n%s", 1+k, p.Conclusion, p.Head, n, place[n], strings.Join(render(first), "\n"))
		}
	}
	h.Clock.Advance(time.Hour)
	// The reconcile read the repository again meanwhile, so the window judges it as read.
	if _, err := h.Store.Pool.Exec(t.Context(), `update merge_window_repositories set read_at = $1`, h.Clock.Now()); err != nil {
		t.Fatalf("read the repository again: %v", err)
	}
	h.Pass()
	rest := w.since()
	holds := make([]string, 0, len(rest))
	for _, p := range rest {
		if p.Conclusion != "success" {
			holds = append(holds, p.Head)
		}
	}
	slices.Sort(holds)
	wantHolds := []string{heads[5], heads[6]}
	slices.Sort(wantHolds)
	if len(rest) != 2 || !slices.Equal(holds, wantHolds) {
		t.Fatalf("the pass an hour later posted\n%s\nwant #5's and #6's holds", strings.Join(render(rest), "\n"))
	}

	for _, row := range []struct {
		name              string
		slots             int
		failure, ordinary bool
		want              []string
	}{
		{name: "groups_only_one_slot", slots: 1, want: []string{"front"}},
		{name: "group_before_ordinary_one_slot", slots: 1, ordinary: true, want: []string{"front"}},
		{name: "group_before_failure_one_slot", slots: 1, failure: true, ordinary: true, want: []string{"front"}},
		{name: "groups_before_failure_two_slots", slots: 2, failure: true, ordinary: true, want: []string{"front", "back"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := mergewindowtest.NewHarness(t, storetest.Open(t))
			w := &writes{h: h}
			front, back := strings.Repeat("f", 40), strings.Repeat("a", 40)
			ordinary, failure := strings.Repeat("b", 40), strings.Repeat("c", 40)
			s := mergewindow.Snapshot{
				Repo:           mergewindowtest.Repo,
				DefaultBranch:  "main",
				BaseSHA:        h.Origin.SHA("main"),
				RequiredChecks: []string{"ci-ok"},
				MergeGroups:    []string{front, back},
				Queue:          []mergewindow.QueueEntry{{Group: back, Position: 2}, {Group: front, Position: 1}},
			}
			if row.ordinary {
				s.PullRequests = append(s.PullRequests, pull(1, issueAt("ACME", 10), atHead(ordinary), failedChecks))
			}
			if row.failure {
				s.PullRequests = append(s.PullRequests, pull(2, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #2"}, atHead(failure), failedChecks))
			}
			s.PullRequests = windowAt(s.BaseSHA, s.PullRequests...).PullRequests
			h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
			h.Exec(`insert into merge_window_post_attempts (installation, attempted_at)
				select 'installation:1', $1 from generate_series(1, $2)`, h.Clock.Now().Add(-30*time.Minute), mergewindow.PostsPerHour-row.slots)
			h.Pass()
			label := map[string]string{front: "front", back: "back", ordinary: "ordinary", failure: "failure"}
			var got []string
			for _, post := range w.since() {
				got = append(got, label[post.Head])
				conclusion := "success"
				if post.Head == failure {
					conclusion = "action_required"
				}
				if post.Method != http.MethodPost || post.Conclusion != conclusion {
					t.Fatalf("posted %+v, want a create concluding %s", post, conclusion)
				}
			}
			if !slices.Equal(got, row.want) || h.GitHub.Attempts() != row.slots {
				t.Fatalf("with %d slots posted %v in %d attempts, want %v", row.slots, got, h.GitHub.Attempts(), row.want)
			}
		})
	}
}

// A group destroyed while its acknowledgement waits for a budget slot is no longer a subject.
// The retry reloads live groups rather than publishing the old pass's success.
func TestEvaluatorDoesNotPostAGroupDestroyedDuringBudgetWait(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Clock = clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
	h.Evaluator.Clock = h.Clock
	w := &writes{h: h}
	group := strings.Repeat("f", 40)
	h.MergeGroup(group)
	start := h.Clock.Now()
	h.Exec(`insert into merge_window_post_attempts (installation, attempted_at)
		select 'installation:1', $1 from generate_series(1, $2)`, start, mergewindow.PostsPerMinute)
	due := h.Pass()
	if want := start.Add(time.Minute); !due.Equal(want) {
		t.Fatalf("the budget wait ends at %v, want %v", due, want)
	}
	w.require(t, "the group waiting for the minute's budget")
	h.Clock.Advance(30 * time.Second)
	h.Deliver(map[string]any{"kind": "merge_group", "action": "destroyed", "head_sha": group,
		"head_ref": "gh-readonly-queue/main/pr-1", "base_sha": h.Origin.SHA("main")})
	h.Clock.Set(due.Add(time.Microsecond))
	h.Pass()
	w.require(t, "the first pass after the destroyed group's budget retry")
	h.Clock.Advance(mergewindow.PassInterval)
	h.Pass()
	w.require(t, "a later pass after the group was destroyed")
	if latest, posted := h.GitHub.LatestCheckRun(group); posted || h.GitHub.Attempts() != 0 {
		t.Fatalf("the destroyed group received a late run %+v in %d attempts", latest, h.GitHub.Attempts())
	}
}

// A refused check write holds back the writes, not the judgement. Here the conflict worker is down,
// so #1's question about #2 is unanswered, and #2's success, the one write the pass plans, meets an
// hour's budget spent 20 minutes ago, which frees 40 minutes later. The next pass of the unchanged
// repository, a minute later, asks the worker again, as a pass with unanswered questions and no
// refused write does (passRetryAfter's ceiling is a minute). On 2027-01-01 cybermonklabs/legion's
// pass at 18:05:12Z had 4,966 of 13,141 conflict questions unanswered, no admission, and a refused
// write whose budget freed at 18:31Z. Negative control: a pass whose retry is the budget's time, or
// the 15-minute fact wait if sooner, holds the repository's next pass, asks nothing a minute later,
// and the test fails.
func TestARefusedCheckWriteLeavesUnansweredConflictQuestionsToThePassRetry(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newPair(t)
	x.h.Approve(2, x.q)
	start := time.Now().UTC().Truncate(time.Second)
	x.h.Clock = clocktest.New(start)
	x.h.Evaluator.Clock = x.h.Clock
	var asked atomic.Int64
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(down.Close)
	x.h.Evaluator.Worker = conflicts.NewClient(down.URL, down.Client())
	x.h.Exec(`insert into merge_window_post_attempts (installation, attempted_at)
		select 'installation:1', $1 from generate_series(1, $2)`, start.Add(-20*time.Minute), mergewindow.PostsPerHour)
	x.h.Pass()
	x.w.require(t, "the pass whose one write meets the spent budget")
	first := asked.Load()
	if first == 0 {
		t.Fatal("the first pass asked the conflict worker nothing")
	}
	x.h.Clock.Advance(time.Minute)
	x.h.Pass()
	if asked.Load() == first {
		var retry time.Time
		if err := x.h.Store.Pool.QueryRow(t.Context(), `select coalesce(retry_at, 'epoch') from merge_window_passes where repo = $1`, mergewindowtest.Repo).Scan(&retry); err != nil {
			t.Fatal(err)
		}
		t.Fatalf("a minute after a pass with an unanswered conflict question and a refused write, the next pass asked the worker nothing; the stored retry is %s, %s after the first pass",
			retry.UTC().Format(time.RFC3339Nano), retry.Sub(start))
	}
}

// Two repositories of one installation share its hourly cap, so a pass posts the successes of both
// first, in one delivery-rank order, and then the holds of both that revoke no pass. The pass's
// first repository, o/r, has only successes, at places 20 and 30 on the board; its second, o/q,
// has two failures, pull requests whose Dispatch issue was not read and which have no run yet, and
// successes at places 10 and 40. No pull request is ready (ci-ok failed at each head), so none
// holds another and the conflict worker is asked nothing. The heads run against the ranks and
// o/q's name sorts before o/r's, so neither the heads' order, the repositories' order in the pass
// nor their names' order is the delivery order. With three posts left in the hour, the pass posts
// o/q's place 10 and o/r's places 20 and 30, and the pass an hour later o/q's deferred place 40
// first and then its two failures.
// Negative controls: posting each repository's own plan in turn posts o/r's places 20 and 30
// before o/q's place 10; posting failures first posts o/q's two failures in the first pass. Either
// fails the test.
func TestEvaluatorPostOrderAcrossRepositoriesOfOneInstallation(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	// These heads are not commits of the origin, so the git worker's answer that each merges
	// with main stands in for the real worker's, which cannot fetch them.
	h.AnswerGitForEveryHead(conflicts.VerdictClean)
	h.Evaluator.FactWait = -1
	w := &writes{h: h}
	base := h.Origin.SHA("main")
	head := func(digit string) string { return strings.Repeat(digit, 40) }
	holdA, holdB, at40, at30, at20, at10 := head("a"), head("b"), head("c"), head("d"), head("e"), head("f")
	label := map[string]string{holdA: "o/q #1", holdB: "o/q #2", at10: "o/q #3 (place 10)", at20: "o/r #1 (place 20)", at30: "o/r #2 (place 30)", at40: "o/q #4 (place 40)"}
	unread := func(n int) mergewindow.DeliveryRank {
		return mergewindow.DeliveryRank{Unread: fmt.Sprintf("the Dispatch issue of #%d", n)}
	}
	failed := failedChecks
	open := func(n int, rank mergewindow.DeliveryRank, at string) mergewindow.PullRequest {
		return pull(n, rank, atHead(at), failed)
	}
	prs := map[string][]mergewindow.PullRequest{
		"o/r": {open(1, issueAt("ACME", 20), at20), open(2, issueAt("ACME", 30), at30)},
		"o/q": {open(1, unread(1), holdA), open(2, unread(2), holdB), open(3, issueAt("ACME", 10), at10), open(4, issueAt("ACME", 40), at40)},
	}
	h.Evaluator.Repos = []string{"o/r", "o/q"}
	h.Evaluator.Load = func(_ context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		return liveWindow(repo, base, now, prs[repo]...), nil
	}
	if _, err := h.Store.Pool.Exec(t.Context(), `insert into merge_window_post_attempts (installation, attempted_at)
		select 'installation:1', $1 from generate_series(1, $2)`, h.Clock.Now().Add(-30*time.Minute), mergewindow.PostsPerHour-3); err != nil {
		t.Fatalf("spend all but three of the hour's posts: %v", err)
	}
	// posts is each create since the last read, in order, as its conclusion and its pull request.
	posts := func() []string {
		var lines []string
		for _, p := range w.since() {
			lines = append(lines, p.Method+" "+p.Conclusion+" "+label[p.Head])
		}
		return lines
	}
	h.Pass()
	if got, want := posts(), []string{"POST success o/q #3 (place 10)", "POST success o/r #1 (place 20)", "POST success o/r #2 (place 30)"}; !slices.Equal(got, want) {
		t.Fatalf("the pass with three posts left in the hour posted\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	h.Clock.Advance(time.Hour)
	h.Pass()
	if got, want := posts(), []string{"POST success o/q #4 (place 40)", "POST action_required o/q #1", "POST action_required o/q #2"}; !slices.Equal(got, want) {
		t.Fatalf("the pass an hour later posted\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

// An installation's posts wait for its own repositories and for the installations judged before
// it, never for those after it: a pass judges the repositories of one installation, posts their
// verdicts, and only then judges the next installation's. o/r is the pass's first repository, on
// installation 1, and x/r its second, on installation 2; o/r's one pull request is free and asks
// the worker nothing, and x/r's two ask it one question. When the worker is asked x/r's question,
// o/r's run is on GitHub already. Negative control: judging every repository of every
// installation before any post asks x/r's question before o/r's run is posted, and the test fails.
func TestEvaluatorPostOrderOfTwoInstallations(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.GitHub.SetInstallation("x", 2)
	w := &writes{h: h}
	head := func(n int) string { return fmt.Sprintf("%040x", n) }
	first, lower, higher := head(1), head(2), head(3)
	label := map[string]string{first: "o/r #1", lower: "x/r #1 (place 20)", higher: "x/r #2 (place 10)"}
	var mu sync.Mutex
	asked := 0
	worker := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var req conflicts.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("a worker request that is no conflict request: %v", err)
		}
		if req.Repo == "x/r" {
			mu.Lock()
			asked++
			mu.Unlock()
			if _, posted := h.GitHub.LatestCheckRun(first); !posted {
				t.Errorf("the worker was asked x/r's question before o/r's run was posted")
			}
		}
		out := conflicts.Response{}
		for _, q := range req.Questions {
			out.Answers = append(out.Answers, conflicts.Answer{Question: q, Verdict: conflicts.VerdictClean, Files: []string{}, Method: conflicts.MethodVersion})
		}
		_ = json.NewEncoder(rw).Encode(out)
	}))
	t.Cleanup(worker.Close)
	h.Evaluator.Worker = conflicts.NewClient(worker.URL, worker.Client())
	h.Evaluator.Repos = []string{"o/r", "x/r"}
	windows := map[string]mergewindow.Snapshot{
		"o/r": window(pull(1, issueAt("ACME", 10), atHead(first))),
		"x/r": window(pull(1, issueAt("ACME", 20), atHead(lower)), pull(2, issueAt("ACME", 10), atHead(higher))),
	}
	h.Evaluator.Load = func(_ context.Context, repo string, _ time.Time) (mergewindow.Snapshot, error) {
		s := windows[repo]
		s.Repo = repo
		return s, nil
	}
	h.Pass()
	mu.Lock()
	questions := asked
	mu.Unlock()
	if questions == 0 {
		t.Fatal("the pass asked the worker nothing of x/r, so it proves nothing")
	}
	var got []string
	for _, p := range w.since() {
		got = append(got, p.Method+" "+p.Conclusion+" "+label[p.Head])
	}
	if want := []string{"POST success o/r #1", "POST success x/r #2 (place 10)", "POST success x/r #1 (place 20)"}; !slices.Equal(got, want) {
		t.Fatalf("the pass posted\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	rows, err := h.Store.Pool.Query(t.Context(), `select repo || ' ' || installation from merge_window_post_attempts order by id`)
	if err != nil {
		t.Fatal(err)
	}
	var attempts []string
	for rows.Next() {
		var attempt string
		if err := rows.Scan(&attempt); err != nil {
			t.Fatal(err)
		}
		attempts = append(attempts, attempt)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"o/r installation:1", "x/r installation:2", "x/r installation:2"}; !slices.Equal(attempts, want) {
		t.Fatalf("the pass's check-write attempts were charged to\n  %s\nwant\n  %s", strings.Join(attempts, "\n  "), strings.Join(want, "\n  "))
	}
}

// A repository of an installation that a pass cannot plan holds back no post of another of its
// repositories, whatever keeps it out: a retry backoff, a read that fails, a judgement that settles
// it, or a check-token mint that fails. The window judges each repository from its own snapshot,
// so no hold of one stands for another's pull request. o/r and o/q are of one installation. o/r's
// one verdict is a failure (#1's Dispatch issue is not read); o/q, empty until then, opens a pull
// request that is free a second later. Where GitHub answers o/r's first post 502, o/r waits out its
// pass backoff, and o/q's success posts a second later, with or without o/r's load failing then;
// o/r's failure posts once its backoff ends. Where o/r's failure was posted and o/r, changed a
// second later, cannot have its posted verdicts read, o/q's success and then its new failure post a
// second later, and o/r's new failure once its backoff ends. Where o/r's check-token mint fails,
// o/q's success takes the one place left in the installation's hour a second later, and o/r's
// failure, minted past its retry time, waits for the hour; where o/q's success is already planned
// at the pass that cannot mint, it posts in that pass, and o/r's failure after o/r's backoff.
// Negative control: holding back the ordinary successes of an installation while one of its
// repositories cannot be planned, as before, posts none of o/q's success in the pass a second
// later, or in the pass that cannot mint, and each row fails.
func TestEvaluatorPostOrderHoldsNothingBackForARepositoryInItsBackoff(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	const (
		first, second = "POST action_required o/r #1", "POST success o/q #1"
	)
	for _, row := range []struct {
		name string
		// refused is whether GitHub answers o/r's first post 502, which leaves o/r in its backoff.
		refused bool
		// mintRefused is whether the first mint of o/r's check token fails, after GitHub named its
		// installation, and placesLeft how many posts the installation's hour has left (all at 0).
		mintRefused bool
		placesLeft  int
		// siblingFirst is whether o/q opens its free pull request before the first pass, not a
		// second after it.
		siblingFirst bool
		// fault is what fails of o/r in the pass a second later: "load", its one load, or
		// "verdicts", the read of its posted verdicts once o/r has changed.
		fault string
		// unminted, later and after are the posts of the pass that could not mint o/r's check token,
		// of the pass a second later, and of the pass after both backoffs, which runs only where
		// after is not nil.
		unminted, later, after []string
	}{
		{name: "the held repository", refused: true, later: []string{second}, after: []string{first}},
		{name: "the held repository's read fails", refused: true, fault: "load", later: []string{second}, after: []string{first}},
		{name: "a repository's posted verdicts cannot be read", fault: "verdicts",
			later: []string{second, "POST action_required o/q #2"}, after: []string{"POST action_required o/r #2"}},
		{name: "a repository whose mint fails on its known installation", mintRefused: true, placesLeft: 1, later: []string{second}, after: []string{}},
		{name: "a repository whose mint fails in the pass that plans its sibling's success", mintRefused: true, siblingFirst: true,
			unminted: []string{second}, after: []string{first}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := mergewindowtest.NewHarness(t, storetest.Open(t))
			// These heads are not commits of the origin, so the git worker's answer that each merges
			// with main stands in for the real worker's, which cannot fetch them.
			h.AnswerGitForEveryHead(conflicts.VerdictClean)
			h.Evaluator.FactWait = -1
			h.Clock = clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
			h.Evaluator.Clock = h.Clock
			w := &writes{h: h}
			base := h.Origin.SHA("main")
			held, free, changed, unjudged := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
			label := map[string]string{held: "o/r #1", free: "o/q #1", changed: "o/r #2", unjudged: "o/q #2"}
			failed := failedChecks
			unreadIssue := func(n int) mergewindow.DeliveryRank {
				return mergewindow.DeliveryRank{Unread: fmt.Sprintf("the Dispatch issue of #%d", n)}
			}
			prs := map[string][]mergewindow.PullRequest{
				"o/r": {pull(1, unreadIssue(1), atHead(held), failed)},
			}
			// loads counts o/r's loads, and refuse is the one that fails (none at 0).
			loads, refuse := 0, 0
			h.Evaluator.Repos = []string{"o/r", "o/q"}
			h.Evaluator.Load = func(_ context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
				if repo == "o/r" {
					loads++
					if loads == refuse {
						return mergewindow.Snapshot{}, errors.New("the window could not be read")
					}
				}
				return liveWindow(repo, base, now, prs[repo]...), nil
			}
			// posts is each create since the last read, in order, as its conclusion and its pull request.
			posts := func() []string {
				var lines []string
				for _, p := range w.since() {
					lines = append(lines, p.Method+" "+p.Conclusion+" "+label[p.Head])
				}
				return lines
			}
			requirePosts := func(step string, want ...string) {
				t.Helper()
				if got := posts(); !slices.Equal(got, want) {
					t.Fatalf("%s posted\n  %s\nwant\n  %s", step, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
				}
			}
			if row.placesLeft > 0 {
				if _, err := h.Store.Pool.Exec(t.Context(), `insert into merge_window_post_attempts (installation, attempted_at)
					select 'installation:1', $1 from generate_series(1, $2)`, h.Clock.Now().Add(-30*time.Minute), mergewindow.PostsPerHour-row.placesLeft); err != nil {
					t.Fatalf("spend all but %d of the hour's posts: %v", row.placesLeft, err)
				}
			}
			switch {
			case row.refused:
				h.GitHub.RefuseWrites(http.MethodPost, http.StatusBadGateway, 1)
				h.Pass()
				requirePosts("the pass whose post of o/r's failure GitHub answered 502")
				if n := h.GitHub.Attempts(); n != 1 {
					t.Fatalf("the first pass attempted %d check writes, want o/r's failure alone", n)
				}
			case row.mintRefused:
				if row.siblingFirst {
					prs["o/q"] = []mergewindow.PullRequest{pull(1, issueAt("ACME", 10), atHead(free), failed)}
				}
				h.GitHub.RefuseCheckMints("o/r", http.StatusBadGateway, 1)
				h.Pass()
				requirePosts("the pass that could not mint o/r's check token", row.unminted...)
			default:
				h.Pass()
				requirePosts("the first pass", first)
			}
			prs["o/q"] = []mergewindow.PullRequest{pull(1, issueAt("ACME", 10), atHead(free), failed)}
			h.Clock.Advance(time.Second)
			release := func() {}
			switch row.fault {
			case "load":
				refuse = loads + 1
			case "verdicts":
				prs["o/r"] = append(prs["o/r"], pull(2, unreadIssue(2), atHead(changed), failed))
				prs["o/q"] = append(prs["o/q"], pull(2, unreadIssue(2), atHead(unjudged), failed))
				release = refuseVerdictReads(t, h, "o/r")
			}
			h.Pass()
			requirePosts("the pass a second later", row.later...)
			if row.after == nil {
				return
			}
			release()
			if row.fault == "verdicts" {
				var confirmed bool
				if err := h.Store.Pool.QueryRow(t.Context(), `select confirmed from merge_window_verdicts where repo = 'o/q' and head_sha = $1`, unjudged).Scan(&confirmed); err != nil || !confirmed {
					t.Fatalf("o/q's failure posted while o/r's verdicts could not be read is journaled confirmed %t (%v), want confirmed", confirmed, err)
				}
			}
			h.Clock.Advance(5 * time.Second)
			h.Pass()
			requirePosts("the pass after both backoffs", row.after...)
		})
	}
}

// refuseVerdictReads makes each read of repo's posted verdicts fail in h's database until the
// release it answers is called, which puts the table back as it was: merge_window_verdicts becomes
// a view of its rows whose filter raises at a row of repo, through which every other statement
// reads and writes the table's rows as before, and repo is given a row at a head no pull request
// has, so each read of repo's posted verdicts meets one.
func refuseVerdictReads(t *testing.T, h *mergewindowtest.Harness, repo string) (release func()) {
	t.Helper()
	publicationSQL(t, h, `alter table merge_window_verdicts rename to merge_window_verdict_rows;
		create table merge_window_unreadable (repo text primary key);
		create function merge_window_readable(subject text) returns boolean language plpgsql volatile as $$
		begin
			if exists (select 1 from merge_window_unreadable u where u.repo = subject) then
				raise exception 'injected refusal to read the posted verdicts of %', subject;
			end if;
			return true;
		end $$;
		create view merge_window_verdicts as select * from merge_window_verdict_rows where merge_window_readable(repo)`)
	const closedHead = `repeat('0', 40)`
	for _, statement := range []string{
		`insert into merge_window_verdict_rows (repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at)
			values ($1, ` + closedHead + `, 1, 'failure', 'a run of a closed head', '', now())`,
		`insert into merge_window_unreadable (repo) values ($1)`,
	} {
		if _, err := h.Store.Pool.Exec(t.Context(), statement, repo); err != nil {
			t.Fatalf("refuse the reads of %s's posted verdicts: %v", repo, err)
		}
	}
	return func() {
		t.Helper()
		if _, err := h.Store.Pool.Exec(t.Context(), `delete from merge_window_verdict_rows where repo = $1 and head_sha = `+closedHead, repo); err != nil {
			t.Fatalf("delete %s's row of a closed head: %v", repo, err)
		}
		publicationSQL(t, h, `drop view merge_window_verdicts; drop function merge_window_readable(text);
			drop table merge_window_unreadable; alter table merge_window_verdict_rows rename to merge_window_verdicts`)
	}
}

// A failed check-token mint is retried at the repository's stored retry time, not at every pass.
// Five passes a second apart make one installation lookup and one refused mint; the pass at the
// retry time makes one more. A fresh replica asks GitHub nothing for a completed input, and an
// unread window mints nothing until it recovers. Minting before classification makes the completed
// and unread rows fail; minting held input makes the new-input row fail inside its backoff.
func TestEvaluatorPostOrderTriesAFailingMintOncePerBackoff(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	for _, row := range []struct {
		name string
		// complete is whether a pass whose mint works first completes the repository's input,
		// which then stands unchanged.
		complete bool
		// unreadable is whether every load of the repository's window fails until the retry time.
		unreadable bool
	}{
		{name: "a repository whose input is new"},
		{name: "a repository whose completed input stands", complete: true},
		{name: "a repository whose window cannot be read", unreadable: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := mergewindowtest.NewHarness(t, storetest.Open(t))
			h.Clock = clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
			h.Evaluator.Clock = h.Clock
			if row.complete {
				h.Pass()
				var completed string
				if err := h.Store.Pool.QueryRow(t.Context(), `select completed from merge_window_passes where repo = $1`, mergewindowtest.Repo).Scan(&completed); err != nil || completed == "" {
					t.Fatalf("the pass whose mint worked left completed input %q, %v; want the input it completed", completed, err)
				}
				h.Clock.Advance(time.Second)
				// A fresh replica holds no check token and must skip the completed input whole.
				h.Evaluator = replica(h.Evaluator)
			}
			readable, load := !row.unreadable, h.Evaluator.Load
			h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
				if !readable {
					return mergewindow.Snapshot{}, errors.New("the window could not be read")
				}
				return load(ctx, repo, now)
			}
			recorder := &requestRecorder{}
			h.Evaluator.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: recorder}))
			h.GitHub.RefuseCheckMints(mergewindowtest.Repo, http.StatusBadGateway, 100)
			requireAttempts := func(step string, want int) {
				t.Helper()
				lookups, mints := 0, 0
				for _, r := range recorder.requests() {
					switch {
					case r.method == http.MethodGet && r.path == "/repos/"+mergewindowtest.Repo+"/installation":
						lookups++
					case r.method == http.MethodPost && strings.HasSuffix(r.path, "/access_tokens") && r.status == http.StatusBadGateway:
						mints++
					}
				}
				if lookups != want || mints != want {
					t.Fatalf("%s: GitHub saw %d installation lookups and %d refused Checks write mints, want %d of each", step, lookups, mints, want)
				}
			}
			start := h.Clock.Now()
			for range 5 {
				h.Pass()
				h.Clock.Advance(time.Second)
			}
			want := 1
			if row.complete || row.unreadable {
				want = 0
			}
			requireAttempts("five passes a second apart inside the first backoff", want)
			// The first backoff is five seconds, and the second ten (passRetryAfter).
			h.Clock.Set(start.Add(5 * time.Second))
			h.Pass()
			requireAttempts("the pass at the retry time", 2*want)
			if !row.unreadable {
				return
			}
			readable = true
			h.GitHub.RefuseCheckMints(mergewindowtest.Repo, 0, 0)
			h.Clock.Set(start.Add(15 * time.Second))
			h.Pass()
			var completed string
			if err := h.Store.Pool.QueryRow(t.Context(), `select completed from merge_window_passes where repo = $1`, mergewindowtest.Repo).Scan(&completed); err != nil || completed == "" {
				t.Fatalf("the recovery pass left completed input %q, %v; want the input it completed", completed, err)
			}
			if got := h.GitHub.CheckMints(mergewindowtest.Repo); got != 1 {
				t.Fatalf("the unread phase and recovery made %d Checks write mints, want the recovery's one mint", got)
			}
		})
	}
}

// A replica without a held repository's check token neither mints it nor reads the repository's
// installation before its stored retry time, changed input included, and holds back no post of
// another repository: o/q's success posts at once, and its patch a second later. At the retry time
// the replica mints o/r's token and posts o/r's failures.
// Negative controls: minting a held repository fails the mint count; reading its installation, as
// the pass did to hold back the other's successes, fails the lookup count; holding back o/q's
// success until o/r is planned posts nothing before the retry. Each fails the test.
func TestEvaluatorPostOrderHoldsNothingBackForARepositoryWithoutAToken(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	for _, row := range []struct {
		name                      string
		mintRefused, changedInput bool
	}{
		{name: "a refused post leaves its token on the first replica"},
		{name: "a refused mint leaves no token", mintRefused: true},
		{name: "changed input still waits after a refused mint", mintRefused: true, changedInput: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := mergewindowtest.NewHarness(t, storetest.Open(t))
			// These heads are not commits of the origin, so the git worker's answer that each merges
			// with main stands in for the real worker's, which cannot fetch them.
			h.AnswerGitForEveryHead(conflicts.VerdictClean)
			h.Evaluator.FactWait = -1
			h.Clock = clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
			h.Evaluator.Clock = h.Clock
			w := &writes{h: h}
			held, free, changed := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
			failed := failedChecks
			unreadRank := mergewindow.DeliveryRank{Unread: "the Dispatch issue of #1"}
			prs := map[string][]mergewindow.PullRequest{
				"o/r": {pull(1, unreadRank, atHead(held), failed)},
			}
			h.Evaluator.Repos = []string{"o/r", "o/q"}
			base := h.Origin.SHA("main")
			h.Evaluator.Load = func(_ context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
				return liveWindow(repo, base, now, prs[repo]...), nil
			}
			if row.mintRefused {
				h.GitHub.RefuseCheckMints("o/r", http.StatusBadGateway, 100)
			} else {
				h.GitHub.RefuseWrites(http.MethodPost, http.StatusBadGateway, 1)
			}
			start := h.Clock.Now()
			h.Pass()
			w.require(t, "the first replica's failed pass")
			var pending string
			var retryAt time.Time
			if err := h.Store.Pool.QueryRow(t.Context(), `select pending, retry_at from merge_window_passes where repo='o/r'`).Scan(&pending, &retryAt); err != nil {
				t.Fatal(err)
			}
			if pending == "" || !retryAt.After(start.Add(2*time.Second)) {
				t.Fatalf("the first replica left pending %q and retry %s, want an input held past the next passes", pending, retryAt)
			}
			if got := h.GitHub.CheckMints("o/r"); got != 1 {
				t.Fatalf("the first replica made %d Checks write mints for o/r, want 1", got)
			}
			second := replica(h.Evaluator)
			recorder := &requestRecorder{}
			second.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: recorder}))
			prs["o/q"] = []mergewindow.PullRequest{pull(1, issueAt("ACME", 10), atHead(free), failed)}
			if row.changedInput {
				prs["o/r"] = append(prs["o/r"], pull(2, unreadRank, atHead(changed), failed))
			}
			h.GitHub.RefuseCheckMints("o/r", http.StatusBadGateway, 100)
			for pass, want := range []write{create(free, "success", freeTitle(1)), patch(free)} {
				if pass > 0 {
					prs["o/q"][0].Rank = issueAt("ACME", 20)
				}
				h.Clock.Advance(time.Second)
				if next := second.Pass(t.Context()); !next.Equal(retryAt) {
					t.Fatalf("the second replica's next pass = %s, want the stored retry %s", next, retryAt)
				}
				w.require(t, "the second replica before o/r's retry time", want)
				if got := h.GitHub.CheckMints("o/r") - 1; got != 0 {
					t.Fatalf("the second replica made %d Checks write mints for held o/r, want 0", got)
				}
			}
			lookups := 0
			for _, request := range recorder.requests() {
				if request.method == http.MethodGet && request.path == "/repos/o/r/installation" {
					lookups++
				}
			}
			if lookups != 0 {
				t.Fatalf("the second replica made %d installation lookups for held o/r, want none", lookups)
			}
			var heldPending string
			var heldRetry time.Time
			if err := h.Store.Pool.QueryRow(t.Context(), `select pending, retry_at from merge_window_passes where repo='o/r'`).Scan(&heldPending, &heldRetry); err != nil {
				t.Fatal(err)
			}
			if heldPending != pending || !heldRetry.Equal(retryAt) {
				t.Fatalf("the held repository changed pending or retry: %q at %s, want %q at %s", heldPending, heldRetry, pending, retryAt)
			}
			h.GitHub.RefuseCheckMints("o/r", 0, 0)
			h.Clock.Set(retryAt)
			second.Pass(t.Context())
			posted := w.since()
			want := []string{held + " action_required"}
			if row.changedInput {
				want = []string{held + " action_required", changed + " action_required"}
			}
			var got []string
			for _, post := range posted {
				got = append(got, post.Head+" "+post.Conclusion)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("the retry posted %v, want o/r's failures alone: %v", got, want)
			}
			var completed string
			if err := h.Store.Pool.QueryRow(t.Context(), `select completed from merge_window_passes where repo='o/r'`).Scan(&completed); err != nil {
				t.Fatal(err)
			}
			if completed == "" || row.changedInput && completed == pending {
				t.Fatalf("the retry completed input %q, want the current input (previously %q)", completed, pending)
			}
		})
	}
}

// A repository of the installation that a pass cannot plan, unread or without its check token,
// holds back no post of another: beside it, a live merge group's acknowledgement and an ordinary
// success are both written, by create or by summary patch, through the real evaluator's planning
// and publication path, and the other repository's pass completes.
// Negative control: deferring ordinary successes while a sibling cannot be planned, as before,
// writes the group's alone and leaves the pass incomplete, and the test fails.
func TestEvaluatorPostsEveryChangeBesideAnUnavailableSibling(t *testing.T) {
	t.Parallel()
	for _, sibling := range []string{"unread_sibling", "token_held_sibling"} {
		t.Run(sibling, func(t *testing.T) {
			t.Parallel()
			for _, operation := range []string{"create", "patch"} {
				t.Run(operation, func(t *testing.T) {
					t.Parallel()
					h := mergewindowtest.NewHarness(t, storetest.Open(t))
					// These heads are not commits of the origin, so the git worker's answer that each merges
					// with main stands in for the real worker's, which cannot fetch them.
					h.AnswerGitForEveryHead(conflicts.VerdictClean)
					h.Clock = clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
					h.Evaluator.Clock = h.Clock
					w := &writes{h: h}
					group, ordinary := strings.Repeat("f", 40), strings.Repeat("a", 40)
					s := mergewindow.Snapshot{
						Repo:           "o/q",
						DefaultBranch:  "main",
						BaseSHA:        h.Origin.SHA("main"),
						RequiredChecks: []string{"ci-ok"},
					}
					// place moves the ordinary pull request's issue on the board, which changes the
					// repository's input, so the next pass judges it again.
					addHeads := func(place int) {
						s.MergeGroups = []string{group}
						s.Queue = []mergewindow.QueueEntry{{Group: group, Position: 1}}
						s.PullRequests = windowAt(s.BaseSHA, pull(1, issueAt("ACME", place), atHead(ordinary), failedChecks)).PullRequests
					}
					if operation == "patch" {
						addHeads(10)
					}
					unavailable := false
					h.Evaluator.Repos = []string{"o/q"}
					h.Evaluator.Load = func(_ context.Context, repo string, _ time.Time) (mergewindow.Snapshot, error) {
						if repo == "o/r" {
							if unavailable && sibling == "unread_sibling" {
								return mergewindow.Snapshot{}, errors.New("the sibling snapshot could not be read")
							}
							return mergewindow.Snapshot{Repo: repo}, nil
						}
						return s, nil
					}
					h.Pass()
					var originalID int64
					if operation == "patch" {
						w.require(t, "the initial group and ordinary successes",
							create(group, "success", mergeGroupTitle), create(ordinary, "success", freeTitle(1)))
						original, found := h.GitHub.LatestCheckRun(group)
						if !found {
							t.Fatal("the initial pass posted no run at the group")
						}
						originalID = original.ID
					} else {
						w.require(t, "the initially empty repository")
					}
					h.Evaluator.Repos = []string{"o/r", "o/q"}
					unavailable = true
					if sibling == "token_held_sibling" {
						h.GitHub.RefuseCheckMints("o/r", http.StatusBadGateway, 1)
					}
					h.Pass()
					w.require(t, "the pass that discovers the unavailable sibling")
					second := replica(h.Evaluator)
					second.GitHub = h.GitHubClient()
					h.Clock.Advance(time.Second)
					addHeads(20)
					if operation == "patch" {
						h.Exec(`update merge_window_verdicts set summary_sha256 = '' where repo = 'o/q'`)
					}
					attempts, mints := h.GitHub.Attempts(), h.GitHub.CheckMints("o/r")
					second.Pass(t.Context())
					want := []write{create(group, "success", mergeGroupTitle), create(ordinary, "success", freeTitle(1))}
					if operation == "patch" {
						want = []write{patch(group), patch(ordinary)}
					}
					posted := w.require(t, "the live group and the ordinary success beside an unavailable sibling", want...)
					if h.GitHub.Attempts() != attempts+2 || h.GitHub.CheckMints("o/r") != mints {
						t.Fatalf("the pass attempted %d writes and %d sibling mints, want the two writes and no sibling mint",
							h.GitHub.Attempts()-attempts, h.GitHub.CheckMints("o/r")-mints)
					}
					if k := slices.IndexFunc(posted, func(p mergewindowtest.PostedCheckRun) bool { return p.Head == group }); operation == "patch" && posted[k].ID != originalID {
						t.Fatalf("the group's summary patch used run %d, want the original %d", posted[k].ID, originalID)
					}
					var completed string
					if err := h.Store.Pool.QueryRow(t.Context(), `select completed from merge_window_passes where repo='o/q'`).Scan(&completed); err != nil {
						t.Fatal(err)
					}
					if completed == "" {
						t.Fatal("the pass beside an unavailable sibling left its input incomplete, want it completed")
					}
				})
			}
		})
	}
}

// An unread repository is never minted, and its installation is never read, even when a sibling's
// changing input makes the pass judge at every pass: an unread repository holds back nothing, so
// the pass has no use for its installation.
// Negative control: reading an unread repository's installation to group it, as the pass did to
// hold back the others' successes, makes a lookup at the first pass, and the test fails.
func TestEvaluatorPostOrderReadsNoUnreadRepositorysInstallation(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Clock = clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
	h.Evaluator.Clock = h.Clock
	recorder := &requestRecorder{}
	h.Evaluator.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: recorder}))
	h.Evaluator.Repos = []string{"o/r", "o/q"}
	revision := 0
	h.Evaluator.Load = func(_ context.Context, repo string, _ time.Time) (mergewindow.Snapshot, error) {
		if repo == "o/r" {
			return mergewindow.Snapshot{}, errors.New("the window could not be read")
		}
		return mergewindow.Snapshot{Repo: repo, DefaultBranch: fmt.Sprintf("main-%d", revision)}, nil
	}
	for range 5 {
		h.Pass()
		revision++
		h.Clock.Advance(time.Second)
	}
	lookups := 0
	for _, request := range recorder.requests() {
		if request.method == http.MethodGet && request.path == "/repos/o/r/installation" {
			lookups++
		}
	}
	if mints := h.GitHub.CheckMints("o/r"); lookups != 0 || mints != 0 {
		t.Fatalf("the unread repository made %d installation lookups and %d Checks write mints, want none", lookups, mints)
	}
	if mints := h.GitHub.CheckMints("o/q"); mints == 0 {
		t.Fatal("the sibling made no Checks write mint, so its passes judged nothing and prove nothing")
	}
}

// mintRefusalDelay makes a refused mint consume ten seconds on the evaluator's clock.
type mintRefusalDelay struct {
	requestRecorder
	clock *clocktest.Fake
}

func (d *mintRefusalDelay) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := d.requestRecorder.RoundTrip(request)
	if response != nil && response.StatusCode == http.StatusBadGateway && strings.HasSuffix(request.URL.Path, "/access_tokens") {
		d.clock.Advance(10 * time.Second)
	}
	return response, err
}

// A slow failed mint starts its local backoff when the refusal returns, not before HTTP.
// An unreadable pending write leaves no stored retry time, and changing input must not mint early.
func TestEvaluatorPostOrderStartsMintBackoffAfterTheRefusal(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Clock = clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
	h.Evaluator.Clock = h.Clock
	h.Evaluator.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: &mintRefusalDelay{clock: h.Clock}}))
	revision := 0
	h.Evaluator.Load = func(_ context.Context, repo string, _ time.Time) (mergewindow.Snapshot, error) {
		revision++
		return mergewindow.Snapshot{Repo: repo, DefaultBranch: fmt.Sprintf("main-%d", revision)}, nil
	}
	publicationSQL(t, h, `alter table merge_window_passes add constraint refuse_pending check (false) not valid`)
	h.GitHub.RefuseCheckMints(mergewindowtest.Repo, http.StatusBadGateway, 100)
	requireMints := func(want int) {
		t.Helper()
		if got := h.GitHub.CheckMints(mergewindowtest.Repo); got != want {
			t.Fatalf("a slow refused mint with no stored retry time made %d Checks write mints, want %d", got, want)
		}
	}
	start := h.Clock.Now()
	h.Pass()
	if !h.Clock.Now().Equal(start.Add(10 * time.Second)) {
		t.Fatalf("the refusal returned at %s, want ten seconds after %s", h.Clock.Now(), start)
	}
	requireMints(1)
	h.Pass()
	requireMints(1)
	h.Clock.Set(start.Add(14 * time.Second))
	h.Pass()
	requireMints(1)
	h.Clock.Set(start.Add(15 * time.Second))
	h.Pass()
	requireMints(2)
	returned := h.Clock.Now()
	h.Clock.Set(returned.Add(9 * time.Second))
	h.Pass()
	requireMints(2)
	publicationSQL(t, h, `alter table merge_window_passes drop constraint refuse_pending`)
	h.GitHub.RefuseCheckMints(mergewindowtest.Repo, 0, 0)
	h.Clock.Set(returned.Add(10 * time.Second))
	h.Pass()
	requireMints(3)
	var completed string
	if err := h.Store.Pool.QueryRow(t.Context(), `select completed from merge_window_passes where repo=$1`, mergewindowtest.Repo).Scan(&completed); err != nil || completed == "" {
		t.Fatalf("the recovered pass completed %q, %v; want its current input", completed, err)
	}
}

// mintState is repository o/r's stored retry time of the same input's publication, of its next
// fresh check-token mint, and the start of the unread gap whose one give-way mint was tried.
func mintState(t *testing.T, h *mergewindowtest.Harness) (retryAt, mintRetryAt, giveWaySince *time.Time) {
	t.Helper()
	if err := h.Store.Pool.QueryRow(t.Context(), `select retry_at, mint_retry_at, mint_give_way_since from merge_window_passes where repo = $1`,
		mergewindowtest.Repo).Scan(&retryAt, &mintRetryAt, &giveWaySince); err != nil {
		t.Fatalf("read the repository's stored retry times: %v", err)
	}
	return retryAt, mintRetryAt, giveWaySince
}

// requireTime fails the test unless got holds want.
func requireTime(t *testing.T, what string, got *time.Time, want time.Time) {
	t.Helper()
	if got == nil || !got.Equal(want) {
		t.Fatalf("%s = %v, want %s", what, got, want.Format(time.RFC3339Nano))
	}
}

// requireHeads fails the test unless the creates and patches since the last read of w are
// exactly want, each as "<head> <conclusion>", in any order.
func requireHeads(t *testing.T, step string, w *writes, want ...string) {
	t.Helper()
	var got []string
	for _, p := range w.since() {
		got = append(got, p.Head+" "+p.Conclusion)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("%s wrote\n  %s\nwant\n  %s", step, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

// gapWindow is one repository, o/r, whose one pull request names no issue a read decided, so the
// window fails it as Not judged until the repository gives way. The repository's last complete
// read began readAge before the first pass, and bound is the first moment past
// mergewindow.GitHubReadBound, where the window gives way.
type gapWindow struct {
	h           *mergewindowtest.Harness
	w           *writes
	start, read time.Time
	bound       time.Time
	held        string
	prs         []mergewindow.SnapshotPullRequest
}

func newGapWindow(t *testing.T, readAge time.Duration) *gapWindow {
	t.Helper()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Evaluator.FactWait = -1
	g := &gapWindow{h: h, w: &writes{h: h}, start: time.Now().UTC().Truncate(time.Second), held: strings.Repeat("a", 40)}
	g.read = g.start.Add(-readAge)
	g.bound = g.read.Add(15*time.Minute + time.Nanosecond)
	h.Clock = clocktest.New(g.start)
	h.Evaluator.Clock = h.Clock
	base := h.Origin.SHA("main")
	g.prs = []mergewindow.SnapshotPullRequest{{PullRequest: pull(1, mergewindow.DeliveryRank{}, atHead(g.held), failedChecks)}}
	h.Evaluator.Load = func(_ context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		return mergewindow.BuildSnapshot(mergewindow.SnapshotInput{Repo: repo, ReadAt: &g.read, GitHubReadinessCompleteAt: &g.read, DefaultBranch: "main", BaseSHA: base,
			RequiredChecks: []string{"ci-ok"}, PullRequests: snapshotPullsAt(base, g.prs)}, now), nil
	}
	return g
}

func (g *gapWindow) recordEarlierSuccess(t *testing.T) {
	t.Helper()
	run, ok := g.h.GitHub.LatestCheckRun(g.held)
	if !ok || run.Conclusion != "action_required" {
		t.Fatalf("the setup's run = %+v (present %t), want a completed unread settlement", run, ok)
	}
	run.Method, run.Conclusion, run.Title = http.MethodPatch, "success", freeTitle(1)
	run.Summary = "Dispatch cleared this head during the previous read."
	g.h.GitHub.LandLatePatch(run)
	if tag := g.h.Exec(`update merge_window_verdicts set conclusion = 'success', title = $3, summary_sha256 = ''
		where repo = $1 and head_sha = $2`, mergewindowtest.Repo, g.held, run.Title); tag.RowsAffected() != 1 {
		t.Fatalf("recorded %d earlier successes, want one on the subject", tag.RowsAffected())
	}
	g.w.since()
}

func failedChecks(p *mergewindow.PullRequest) {
	p.GitHubReadiness.HeadChecks.Contexts[0].Conclusion = "FAILURE"
}

func liveWindow(repo, base string, at time.Time, prs ...mergewindow.PullRequest) mergewindow.Snapshot {
	s := windowAt(base, prs...)
	for i := range s.PullRequests {
		p := &s.PullRequests[i]
		if p.GitHubReadiness != nil {
			o := *p.GitHubReadiness
			o.ReadAt = at
			if o.Rules != nil {
				rules := *o.Rules
				rules.ReadAt = at
				o.Rules = &rules
			}
			p.GitHubReadiness = &o
		}
	}
	s.Repo, s.GitHubReadinessCompleteAt = repo, &at
	return s
}

// A repository whose post GitHub refused holds only the same input's next publication back, at its
// stored retry time. Another replica, which holds no check token, mints and posts changed input in
// its first pass, however far off that retry time is. Negative control: holding a repository
// without a token to its publication retry time whatever its input makes the replica wait, and the
// test fails.
func TestEvaluatorPostOrderPostsChangedInputOnAFreshReplicaAfterARefusedPost(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	g := newGapWindow(t, 0)
	h := g.h
	changed := strings.Repeat("c", 40)
	h.GitHub.RefuseWrites(http.MethodPost, http.StatusBadGateway, 1)
	h.Pass()
	requireHeads(t, "the pass whose post GitHub answered 502", g.w)
	retryAt, mintRetryAt, _ := mintState(t, h)
	if !retryAt.After(g.start.Add(2*time.Second)) || mintRetryAt != nil {
		t.Fatalf("the refused post left retry %v and mint retry %v, want a retry time past the next pass and no mint retry", retryAt, mintRetryAt)
	}
	g.prs = append(g.prs, mergewindow.SnapshotPullRequest{PullRequest: pull(2, mergewindow.DeliveryRank{}, atHead(changed), failedChecks)})
	h.Clock.Advance(time.Second)
	replica(h.Evaluator).Pass(t.Context())
	requireHeads(t, "the fresh replica's first pass over changed input", g.w, g.held+" action_required", changed+" action_required")
	if got := h.GitHub.CheckMints(mergewindowtest.Repo); got != 2 {
		t.Fatalf("the two replicas made %d Checks write mints, want one each", got)
	}
}

// At the bound a repository's changed input is its give-way, and a fresh replica mints and posts it
// at that moment although a refused post's retry time is still ahead. Negative control: holding a
// repository without a token to its publication retry time whatever its input posts nothing at the
// bound, and the test fails.
func TestEvaluatorPostOrderGivesWayOnAFreshReplicaAfterARefusedPost(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	g := newGapWindow(t, mergewindow.GitHubReadBound-3*time.Second)
	h := g.h
	h.GitHub.RefuseWrites(http.MethodPost, http.StatusBadGateway, 1)
	h.Pass()
	requireHeads(t, "the pass whose post GitHub answered 502", g.w)
	retryAt, _, _ := mintState(t, h)
	if retryAt == nil || !retryAt.After(g.bound) {
		t.Fatalf("the refused post left retry %v, want a time after the bound %s", retryAt, g.bound.Format(time.RFC3339Nano))
	}
	h.Clock.Set(g.bound)
	replica(h.Evaluator).Pass(t.Context())
	requireHeads(t, "the fresh replica's pass at the bound", g.w, g.held+" action_required")
}

// A refused mint holds the next fresh mint on every replica, and the bound lets one more through
// although it is still held: GitHub has recovered by then, so a fresh replica mints and posts the
// give-way at the bound, and the mint's success ends the hold. Negative control: letting no mint
// through the hold at the bound posts nothing there, and the test fails.
func TestEvaluatorPostOrderGivesWayThroughAMintBackoff(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	g := newGapWindow(t, mergewindow.GitHubReadBound-3*time.Second)
	h := g.h
	h.GitHub.RefuseCheckMints(mergewindowtest.Repo, http.StatusBadGateway, 1)
	h.Pass()
	requireHeads(t, "the pass whose mint GitHub answered 502", g.w)
	_, mintRetryAt, _ := mintState(t, h)
	requireTime(t, "the refused mint's retry time", mintRetryAt, g.start.Add(5*time.Second))
	h.Clock.Set(g.bound)
	replica(h.Evaluator).Pass(t.Context())
	requireHeads(t, "the fresh replica's pass at the bound", g.w, g.held+" action_required")
	_, mintRetryAt, giveWaySince := mintState(t, h)
	requireTime(t, "the gap whose give-way mint was tried", giveWaySince, g.read)
	if mintRetryAt != nil {
		t.Fatalf("the mint that worked left the retry time %v, want none", mintRetryAt)
	}
}

// The give-way mint is one for each unread gap. When it is refused, the new retry time holds every
// replica again, changed input included, and no replica tries again until it passes. Negative
// control: not recording the gap's attempt lets the next replica through at once, and the test
// fails.
func TestEvaluatorPostOrderTriesTheGiveWayMintOncePerGap(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	g := newGapWindow(t, mergewindow.GitHubReadBound-3*time.Second)
	h := g.h
	h.GitHub.RefuseCheckMints(mergewindowtest.Repo, http.StatusBadGateway, 100)
	requireMints := func(step string, want int) {
		t.Helper()
		if got := h.GitHub.CheckMints(mergewindowtest.Repo); got != want {
			t.Fatalf("%s: %d Checks write mints in all, want %d", step, got, want)
		}
	}
	h.Pass()
	requireMints("the pass before the bound", 1)
	h.Clock.Set(g.bound)
	replica(h.Evaluator).Pass(t.Context())
	requireMints("the first replica at the bound", 2)
	requireHeads(t, "the pass whose give-way mint GitHub refused", g.w)
	_, mintRetryAt, giveWaySince := mintState(t, h)
	// PostgreSQL keeps microseconds, and the bound is a nanosecond past a whole second.
	newRetry := g.bound.Add(5 * time.Second).Truncate(time.Microsecond)
	requireTime(t, "the new mint retry time", mintRetryAt, newRetry)
	requireTime(t, "the gap whose give-way mint was tried", giveWaySince, g.read)

	g.prs = append(g.prs, mergewindow.SnapshotPullRequest{PullRequest: pull(2, mergewindow.DeliveryRank{}, atHead(strings.Repeat("c", 40)), failedChecks)})
	h.Clock.Set(g.bound.Add(time.Second))
	next := replica(h.Evaluator).Pass(t.Context())
	requireMints("another replica's pass over changed input inside the new backoff", 2)
	if !next.Equal(newRetry) {
		t.Fatalf("the held replica's next pass = %s, want the mint retry time %s", next.Format(time.RFC3339Nano), newRetry.Format(time.RFC3339Nano))
	}
	h.Clock.Set(newRetry)
	replica(h.Evaluator).Pass(t.Context())
	requireMints("a replica's pass at the new retry time", 3)
}

// A publication with a cached token neither ends nor moves another replica's mint cooldown, so a
// replica with no token still waits for it. Negative control: clearing the mint retry time where
// a pass completes lets the last replica mint at once, and the test fails.
func TestEvaluatorPostOrderKeepsAMintBackoffThroughAnotherReplicasPublication(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	g := newGapWindow(t, 0)
	h := g.h
	h.Pass()
	requireHeads(t, "the first pass", g.w, g.held+" action_required")
	// A fresh replica's mint is refused, and a third replica holds no token either.
	h.GitHub.RefuseCheckMints(mergewindowtest.Repo, http.StatusBadGateway, 1)
	g.prs = append(g.prs, mergewindow.SnapshotPullRequest{PullRequest: pull(2, mergewindow.DeliveryRank{}, atHead(strings.Repeat("c", 40)), failedChecks)})
	h.Clock.Advance(time.Second)
	replica(h.Evaluator).Pass(t.Context())
	requireHeads(t, "the replica whose mint GitHub refused", g.w)
	_, mintRetryAt, _ := mintState(t, h)
	want := h.Clock.Now().Add(5 * time.Second)
	requireTime(t, "the refused mint's retry time", mintRetryAt, want)
	// The first replica still holds its token: it posts both heads, and the cooldown stands.
	g.prs = append(g.prs, mergewindow.SnapshotPullRequest{PullRequest: pull(3, mergewindow.DeliveryRank{}, atHead(strings.Repeat("d", 40)), failedChecks)})
	h.Clock.Advance(time.Second)
	h.Pass()
	requireHeads(t, "the pass with a cached token", g.w, strings.Repeat("c", 40)+" action_required", strings.Repeat("d", 40)+" action_required")
	_, mintRetryAt, _ = mintState(t, h)
	requireTime(t, "the mint retry time after another replica's publication", mintRetryAt, want)
	before := h.GitHub.CheckMints(mergewindowtest.Repo)
	g.prs = append(g.prs, mergewindow.SnapshotPullRequest{PullRequest: pull(4, mergewindow.DeliveryRank{}, atHead(strings.Repeat("e", 40)), failedChecks)})
	h.Clock.Advance(time.Second)
	replica(h.Evaluator).Pass(t.Context())
	if got := h.GitHub.CheckMints(mergewindowtest.Repo); got != before {
		t.Fatalf("a replica with no token made %d Checks write mints inside another replica's mint backoff, want none", got-before)
	}
}

// A refused mint is held for the wait GitHub names, or for the pass backoff when it names none,
// and never for longer than either: a wait shorter than the pass backoff is not stretched to it,
// and an App without Checks write is tried again at the pass backoff, not a minute on. Negative
// controls: the longer of the two, or a fixed minute for a missing grant, fails its row.
func TestEvaluatorPostOrderHoldsAMintForTheWaitGitHubNames(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	for _, row := range []struct {
		name string
		// refuse arranges the refusal; wait is how long the repository is held after it.
		refuse func(h *mergewindowtest.Harness)
		wait   time.Duration
	}{
		{"a rate limit that names two seconds", func(h *mergewindowtest.Harness) {
			h.GitHub.RefuseCheckMintsAfter(mergewindowtest.Repo, http.StatusTooManyRequests, 2*time.Second, 1)
		}, 2 * time.Second},
		{"a rate limit that names ten seconds", func(h *mergewindowtest.Harness) {
			h.GitHub.RefuseCheckMintsAfter(mergewindowtest.Repo, http.StatusTooManyRequests, 10*time.Second, 1)
		}, 10 * time.Second},
		{"a refusal that names none", func(h *mergewindowtest.Harness) {
			h.GitHub.RefuseCheckMints(mergewindowtest.Repo, http.StatusBadGateway, 1)
		}, 5 * time.Second},
		{"an App without Checks write", func(h *mergewindowtest.Harness) {
			h.GitHub.SetChecksPermission("read")
			h.Evaluator.GitHub = h.GitHubClient()
		}, 5 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := mergewindowtest.NewHarness(t, storetest.Open(t))
			h.Clock = clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
			h.Evaluator.Clock = h.Clock
			row.refuse(h)
			start := h.Clock.Now()
			next := h.Pass()
			if want := start.Add(row.wait); !next.Equal(want) {
				t.Fatalf("the pass whose mint was refused answers its next pass at %s, want %s", next.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
			}
			retryAt, mintRetryAt, _ := mintState(t, h)
			requireTime(t, "the stored retry time", retryAt, start.Add(row.wait))
			requireTime(t, "the stored mint retry time", mintRetryAt, start.Add(row.wait))
		})
	}
}

func TestATokenThatCannotWriteChecksPostsNothing(t *testing.T) {
	t.Parallel()
	x := newPair(t)
	var logged logtest.Buffer
	x.h.Evaluator.Log = slog.New(slog.NewJSONHandler(&logged, nil))
	x.h.GitHub.SetChecksPermission("read")
	x.h.Approve(2, x.q)
	// Setup reads cached the old grant. The evaluator must start with the read-only grant.
	x.h.Evaluator.GitHub = x.h.GitHubClient()
	x.h.Pass()
	if got := x.h.GitHub.Attempts(); got != 0 {
		t.Fatalf("a token that reads checks only: %d write attempts, want none", got)
	}
	var errorsNamingChecks int
	for line := range strings.Lines(logged.String()) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("a log line that is no JSON: %q", line)
		}
		if record["level"] == "ERROR" && record["permission"] == "checks" && record["repository"] == mergewindowtest.Repo {
			errorsNamingChecks++
		}
	}
	if errorsNamingChecks != 1 {
		t.Fatalf("logged %d errors naming the Checks permission of %s, want one:\n%s", errorsNamingChecks, mergewindowtest.Repo, logged.String())
	}
}

// replica is another process's evaluator of e's repositories. It reads the rules GitHub applies from
// the same GitHub, as each process's decision passes do.
func replica(e *mergewindow.Evaluator) *mergewindow.Evaluator {
	return &mergewindow.Evaluator{Pool: e.Pool, Load: e.Load, GitHub: e.GitHub, Worker: e.Worker, Repos: e.Repos, Clock: e.Clock, Log: e.Log, Build: e.Build, FactWait: e.FactWait, Rules: e.Rules}
}

func TestCompleteSnapshotCannotHideStaleSuccess(t *testing.T) {
	for _, otherProcess := range []bool{false, true} {
		t.Run(fmt.Sprintf("another replica %t", otherProcess), func(t *testing.T) {
			x := newPair(t)
			h, w := x.h, x.w
			h.Approve(2, x.q)
			h.Pass()
			w.require(t, "complete F", create(x.p, "failure", "Held by #2"), create(x.q, "success", freeTitle(2)))
			first := h.Evaluator
			if otherProcess {
				h.Evaluator = replica(first)
			}
			h.GitHub.RefuseWrites(http.MethodPatch, http.StatusBadGateway, 1)
			h.Settle(2, x.q, "ci-ok")
			h.Pass()
			w.require(t, "partial G publishes P success", create(x.p, "success", freeTitle(1)))
			h.Evaluator = first
			h.Settle(2, x.q)
			h.Pass()
			got := w.since()
			if !slices.ContainsFunc(got, func(p mergewindowtest.PostedCheckRun) bool {
				return p.Head == x.p && p.Conclusion == "failure" && p.Title == "Held by #2"
			}) {
				t.Fatalf("return to F left the stale success: writes %+v", got)
			}
		})
	}
}

func TestSummaryPatchRetriesWithoutNewRun(t *testing.T) {
	for _, status := range []int{http.StatusBadGateway, http.StatusNotFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			x := newPair(t)
			h, w := x.h, x.w
			h.Pass()
			first := w.require(t, "initial run", create(x.p, "success", freeTitle(1)))[0]
			h.Issue("ACME-1", "ACME", 2, "0045")
			h.GitHub.RefuseWrites(http.MethodPatch, status, 1)
			h.Pass()
			w.require(t, "refused patch")
			h.Clock.Advance(time.Minute)
			h.Pass()
			if status == http.StatusNotFound {
				w.require(t, "missing run is replaced", create(x.p, "success", freeTitle(1)))
			} else {
				got := w.require(t, "temporary refusal retries the same run", patch(x.p))
				if got[0].ID != first.ID {
					t.Fatalf("patched run %d, want %d", got[0].ID, first.ID)
				}
			}
		})
	}
}

func TestARefusedPatchForgetsOnlyAProvenForeignAppRun(t *testing.T) {
	t.Parallel()
	// GitHub's documented responses: https://github.com/ianlintner/caretaker/issues/585
	// and https://github.com/probot/probot/issues/1065.
	const invalidAppID = "{\"message\":\"Invalid app_id `2` - check run can only be modified by the GitHub App that created it.\",\"documentation_url\":\"https://docs.github.com/rest/checks/runs#update-a-check-run\"}"
	const invalidAppIDShort = "{\"message\":\"Invalid app_id `2`\",\"documentation_url\":\"https://developer.github.com/v3/checks/runs/#update-a-check-run\"}"
	for _, row := range []struct {
		name           string
		body           string
		appID          int64
		readStatus     int
		appReadStatus  int
		forget         bool
		noConfiguredID bool
	}{
		{name: "foreign app", body: invalidAppID, appID: 2, forget: true},
		{name: "foreign app short response", body: invalidAppIDShort, appID: 2, forget: true},
		{name: "same app", body: invalidAppID, appID: 1},
		{name: "readback fails", body: invalidAppID, appID: 2, readStatus: http.StatusBadGateway},
		{name: "run names no app", body: invalidAppID},
		{name: "unconfigured app id uses GitHub identity", body: invalidAppID, appID: 2, noConfiguredID: true, forget: true},
		{name: "app identity read fails", body: invalidAppID, appID: 2, appReadStatus: http.StatusBadGateway},
		{name: "unrelated forbidden", body: `{"message":"Resource not accessible by integration"}`, appID: 2},
		{name: "secondary rate limit", body: `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`, appID: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			x := newPair(t)
			h, w := x.h, x.w
			if row.noConfiguredID {
				h.Evaluator.GitHub = h.GitHubClientWithID(0)
			}
			h.Pass()
			first := w.require(t, "initial run", create(x.p, "success", freeTitle(1)))[0]
			h.GitHub.SetRunApp(first.ID, row.appID)
			h.GitHub.RefuseRunRead(row.readStatus)
			h.GitHub.RefuseAppRead(row.appReadStatus)
			h.GitHub.RefuseWritesWithBody(http.MethodPatch, http.StatusForbidden, 1, row.body)
			appReads := h.GitHub.PublicationRequests() - h.GitHub.PublicationReads()
			attempts := h.GitHub.Attempts()
			h.Issue("ACME-1", "ACME", 3, "M")
			h.Pass()
			w.require(t, "refused patch")
			if h.GitHub.Attempts() != attempts+1 {
				t.Fatal("the expected patch did not reach GitHub")
			}
			if (row.body == invalidAppID || row.body == invalidAppIDShort) && h.GitHub.RunReads() == 0 {
				t.Fatal("the refused run was not read back")
			}
			if row.body != invalidAppID && row.body != invalidAppIDShort && h.GitHub.RunReads() != 0 {
				t.Fatal("an unrelated refusal read the run back")
			}
			wantAppReads := 0
			if (row.body == invalidAppID || row.body == invalidAppIDShort) && row.readStatus == 0 {
				wantAppReads = 1
			}
			if got := h.GitHub.PublicationRequests() - h.GitHub.PublicationReads() - appReads; got != wantAppReads {
				t.Fatalf("App identity reads = %d, want %d", got, wantAppReads)
			}
			var count int
			if err := h.Store.Pool.QueryRow(t.Context(), `select count(*) from merge_window_verdicts where repo=$1 and head_sha=$2 and check_run_id=$3`, mergewindowtest.Repo, x.p, first.ID).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if want := 1; row.forget && count != 0 {
				t.Fatalf("foreign run %d still has a stored row", first.ID)
			} else if !row.forget && count != want {
				t.Fatalf("refusal removed run %d's stored row", first.ID)
			}
			h.Clock.Advance(time.Minute)
			h.Pass()
			if row.forget {
				got := w.require(t, "foreign run replaced", create(x.p, "success", freeTitle(1)))
				if got[0].ID == first.ID {
					t.Fatalf("replacement reused run %d", first.ID)
				}
			} else {
				got := w.require(t, "retained run retried", patch(x.p))
				if got[0].ID != first.ID {
					t.Fatalf("patched run %d, want %d", got[0].ID, first.ID)
				}
			}
		})
	}
}

func TestPostAttemptsShareInstallationBudget(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("refused %t", refused), func(t *testing.T) {
			h := mergewindowtest.NewHarness(t, storetest.Open(t))
			h.Evaluator.Load = groupLoad(61)
			if refused {
				h.GitHub.RefuseWrites(http.MethodPost, http.StatusForbidden, 60)
			}
			h.Pass()
			if n := h.GitHub.Attempts(); n != 60 {
				t.Fatalf("first repository attempted %d writes, want 60", n)
			}
			other := replica(h.Evaluator)
			other.Repos = []string{"o/other"}
			other.Pass(t.Context())
			if n := h.GitHub.Attempts(); n != 60 {
				t.Fatalf("two repositories and replicas attempted %d writes inside one minute, want 60", n)
			}
			h.Clock.Advance(time.Minute)
			other.Pass(t.Context())
			if n := h.GitHub.Attempts(); n != 120 {
				t.Fatalf("minute boundary attempted %d writes total, want 120", n)
			}
		})
	}
}

// baseRequest is whether req asks only whether each head merges with the request's base itself,
// Protected being that base: the questions of each pull request's conflict with main, which a pass
// asks first, in requests of their own (Evaluator.askBase), not questions of two pull requests.
func baseRequest(req conflicts.Request) bool {
	for _, q := range req.Questions {
		if q.Protected != req.Base {
			return false
		}
	}
	return len(req.Questions) > 0
}

func TestWorkerRepliesSurviveUnrelatedWakes(t *testing.T) {
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	baseCalls, conflictCalls, carryCalls, changed := 0, 0, 0, false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/forward-merges" {
			carryCalls++
			t.Error("the window asked the worker to carry an approval")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.URL.Path != "/v1/conflicts" {
			t.Errorf("the window asked the worker %s, want its conflict questions alone", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var req conflicts.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if req.FetchToken != "fake merge-window contents token" {
			t.Errorf("worker received posting token %q", req.FetchToken)
		}
		if baseRequest(req) {
			baseCalls++
		} else {
			conflictCalls++
		}
		out := conflicts.Response{}
		for _, q := range req.Questions {
			out.Answers = append(out.Answers, conflicts.Answer{Question: q, Verdict: conflicts.VerdictClean, Method: conflicts.MethodVersion})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(server.Close)
	h.Evaluator.Worker = conflicts.NewClient(server.URL, server.Client())
	h.Evaluator.Load = func(_ context.Context, _ string, _ time.Time) (mergewindow.Snapshot, error) {
		s := window(pull(1, issueAt("ACME", 30), atHead(fmt.Sprintf("%040x", 1))),
			pull(2, issueAt("ACME", 20), atHead(fmt.Sprintf("%040x", 2))))
		if changed {
			s.MergeGroups = []string{fmt.Sprintf("%040x", 99)}
		}
		return s, nil
	}
	h.Pass()
	if baseCalls != 1 || conflictCalls != 1 || carryCalls != 0 {
		t.Fatalf("the first pass asked %d requests of the base, %d conflict and %d carry requests, want 1, 1 and 0", baseCalls, conflictCalls, carryCalls)
	}
	changed = true
	h.Pass()
	if baseCalls != 1 || conflictCalls != 1 || carryCalls != 0 {
		t.Fatalf("unrelated wake repeated answered work: base 1 -> %d, conflicts 1 -> %d, carries 0 -> %d", baseCalls, conflictCalls, carryCalls)
	}
}

// A pass whose questions reach the worker's deadline still ends and posts Not judged for them, once
// they have had no answer for their bound (FactWait is negative here, which is no wait;
// TestAMissingFactPostsNotJudgedOnlyAfterTheBound has the wait).
func TestWorkerDeadlineStillPostsNotJudged(t *testing.T) {
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Evaluator.FactWait = -1
	entered := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req conflicts.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		close(entered)
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	h.Evaluator.Worker = conflicts.NewClient(server.URL, server.Client())
	h.Evaluator.Load = func(_ context.Context, _ string, _ time.Time) (mergewindow.Snapshot, error) {
		return window(pull(1, issueAt("ACME", 30), atHead(fmt.Sprintf("%040x", 1))), pull(2, issueAt("ACME", 20), atHead(fmt.Sprintf("%040x", 2)))), nil
	}
	done := make(chan struct{})
	go func() { defer close(done); h.Pass() }()
	testwait.Receive(t, "the worker request to start", entered)
	h.Clock.Advance(5 * time.Minute)
	testwait.Receive(t, "the pass to end at the worker deadline", done)
	if !slices.ContainsFunc(h.Posted(), func(p mergewindowtest.PostedCheckRun) bool {
		return p.Conclusion == "action_required" && strings.HasPrefix(p.Title, "Not judged:")
	}) {
		t.Fatalf("worker deadline published no action_required: %+v", h.Posted())
	}
}

// The conflict with main is the git worker's answer whatever GitHub answers: the pass asks the
// worker one question of a pull request GitHub answers CONFLICTING, whether its head merges with
// main, and a head that conflicts there is not ready, so the pass asks no question of its peers.
func TestABaseConflictIsTheGitWorkersAnswer(t *testing.T) {
	t.Parallel()
	const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) {
		p := pull(1, issueAt("ACME", 30), atHead(head))
		p.GitHubReadiness.Conflict = mergewindow.MergeableConflicting
		p.GitConflict = nil
		return window(p), nil
	}
	var mu sync.Mutex
	var asked []conflicts.Question
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req conflicts.Request
		if r.URL.Path != "/v1/conflicts" || json.NewDecoder(r.Body).Decode(&req) != nil {
			t.Errorf("the pass asked the worker %s", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		asked = append(asked, req.Questions...)
		mu.Unlock()
		res := conflicts.Response{}
		for _, q := range req.Questions {
			res.Answers = append(res.Answers, conflicts.Answer{Question: q, Verdict: conflicts.VerdictChangeConflictsBase, Files: []string{"p.txt"}, Method: conflicts.MethodVersion})
		}
		_ = json.NewEncoder(w).Encode(res)
	}))
	t.Cleanup(server.Close)
	h.Evaluator.Worker = conflicts.NewClient(server.URL, server.Client())
	h.Pass()
	mu.Lock()
	defer mu.Unlock()
	if want := []conflicts.Question{{Head: head, Protected: "base"}}; !slices.Equal(asked, want) {
		t.Fatalf("the pass asked the worker %+v; want only whether #1 merges with main, %+v", asked, want)
	}
	posts := h.Posted()
	if len(posts) != 1 || !strings.Contains(posts[0].Summary, "conflicts with main") {
		t.Fatalf("a conflict with main in git: posts=%+v", posts)
	}
}

func tokensOnTheClock(t *testing.T) (*twoRepositories, time.Time) {
	t.Helper()
	x := newTwoRepositories(t)
	x.h.Clock = clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
	x.h.Evaluator.Clock = x.h.Clock
	x.h.GitHub.DateTokensOn(x.h.Clock.Now)
	return x, x.h.Clock.Now()
}

func (x *twoRepositories) seventySecondsLeft(start time.Time) {
	x.h.Clock.Set(start.Add(58*time.Minute + 50*time.Second))
	x.h.Exec(`update merge_window_repositories set read_at = $1`, x.h.Clock.Now())
}

func (x *twoRepositories) push(n int) string {
	key := fmt.Sprintf("ACME-%d", n)
	head := x.h.Commit(x.h.Origin.SHA("main"), key+" again", map[string]string{key + ".txt": "again\n"})
	x.h.Push(n, head)
	x.h.Approve(n, head)
	x.h.Settle(n, head)
	return head
}

func (x *twoRepositories) onceJudged(repo string, then func()) {
	x.h.Evaluator.OnEvaluation = func(_ context.Context, judged string, _ mergewindow.Snapshot, _ mergewindow.Evaluation) {
		if judged == repo {
			x.h.Evaluator.OnEvaluation = nil
			then()
		}
	}
}

func (x *twoRepositories) firstToken(t *testing.T) string {
	t.Helper()
	posted := x.h.Posted()
	k := slices.IndexFunc(posted, func(p mergewindowtest.PostedCheckRun) bool {
		return p.Method == http.MethodPost && p.Head == x.heads[1]
	})
	if k < 0 {
		t.Fatal("the first pass created no check at #1's head")
	}
	return posted[k].Token
}

func (x *twoRepositories) attempts(t *testing.T) int {
	t.Helper()
	var n int
	if err := x.h.Store.Pool.QueryRow(t.Context(), `select count(*) from merge_window_post_attempts where repo = $1`, mergewindowtest.Repo).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (x *twoRepositories) writesSince(seen int, heads ...string) int {
	n := 0
	for _, p := range x.h.Posted()[seen:] {
		if slices.Contains(heads, p.Head) {
			n++
		}
	}
	return n
}

func (x *twoRepositories) requireRefusedRenewal(t *testing.T, seen, attempts int, own ...string) {
	t.Helper()
	if got, other := x.writesSince(seen, own...), x.writesSince(seen, x.heads[3], x.heads[4]); got != 0 || other == 0 {
		t.Fatalf("after the refused renewal the pass sent %d checks of o/r, want none, and %d of o/s, want some", got, other)
	}
	if got := x.attempts(t); got != attempts {
		t.Fatalf("the refused renewal left o/r with %d check-write attempts, want the %d before the pass", got, attempts)
	}
	retryAt, mintRetryAt, _ := mintState(t, x.h)
	if mintRetryAt == nil || !mintRetryAt.After(x.h.Clock.Now()) {
		t.Fatalf("o/r's mint retry time after the refused renewal = %v, want one after %s", mintRetryAt, x.h.Clock.Now().Format(time.RFC3339Nano))
	}
	requireTime(t, "o/r's retry time after the refused renewal", retryAt, *mintRetryAt)
}

// A mint refused when a token in its last minute is renewed before a repository's first write of a
// pass, a create or an update, sets the same repository-wide mint retry time as a mint refused at
// the start of a pass, and leaves no attempt behind. Here o/r's token enters its last minute while
// o/r is judged, after the pass has grouped its repositories, and GitHub refuses each new one: no
// check of o/r goes out, o/s's checks do, and a fresh replica a second later mints no token for o/r
// until the stored retry time.
func TestEvaluatorPostOrderKeepsRenewalMintBackoffAcrossReplicas(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	for _, first := range []string{"create", "update"} {
		t.Run(first, func(t *testing.T) {
			t.Parallel()
			x, start := tokensOnTheClock(t)
			h := x.h
			h.Pass()
			own := []string{x.heads[1], x.heads[2]}
			if first == "create" {
				own = append(own, x.push(1))
			}
			x.grow(mergewindowtest.Repo, "o/s")
			x.seventySecondsLeft(start)
			x.onceJudged(mergewindowtest.Repo, func() {
				h.Clock.Advance(20 * time.Second)
				h.GitHub.RefuseCheckMints(mergewindowtest.Repo, http.StatusBadGateway, 100)
			})
			mints, attempts, seen := h.GitHub.CheckMints(mergewindowtest.Repo), x.attempts(t), len(h.Posted())
			h.Pass()
			if got := h.GitHub.CheckMints(mergewindowtest.Repo) - mints; got != 1 {
				t.Fatalf("the renewal before o/r's first %s made %d Checks write mints, want 1", first, got)
			}
			x.requireRefusedRenewal(t, seen, attempts, own...)
			x.grow(mergewindowtest.Repo)
			h.Clock.Advance(time.Second)
			h.Exec(`update merge_window_repositories set read_at = $1`, h.Clock.Now())
			second := replica(h.Evaluator)
			second.QueueCaps = h.Evaluator.QueueCaps
			second.GitHub = h.GitHubClient()
			second.Pass(t.Context())
			if got := h.GitHub.CheckMints(mergewindowtest.Repo) - mints; got != 1 {
				t.Fatalf("a fresh replica one second after the refused renewal before o/r's first %s made %d Checks write mints in all, want 1 until the mint retry time", first, got)
			}
		})
	}
}

// A pass reads its check tokens before it judges, and a judgement can outlast the rest of a token.
// Here o/r's token enters its last minute while o/r is judged, after the pass has grouped its
// repositories, so the pass mints a new token before it creates o/r's check at #1's new head.
func TestTheFirstCreateOfAPassUsesATokenThatStillHolds(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x, start := tokensOnTheClock(t)
	h := x.h
	h.Pass()
	old := x.firstToken(t)
	head := x.push(1)
	x.seventySecondsLeft(start)
	x.onceJudged(mergewindowtest.Repo, func() { h.Clock.Advance(20 * time.Second) })
	seen := len(h.Posted())
	h.Pass()
	var created []mergewindowtest.PostedCheckRun
	for _, p := range h.Posted()[seen:] {
		if p.Method == http.MethodPost && p.Head == head {
			created = append(created, p)
		}
	}
	if len(created) != 1 {
		t.Fatalf("the second pass created %d checks at #1's new head, want one", len(created))
	}
	if created[0].Token == old || !h.GitHub.Minted(created[0].Token) {
		t.Fatalf("the second pass created o/r's check with the token of the first pass, which ends within the minute (%t), or with one the fake did not mint", created[0].Token == old)
	}
}

type afterFirst struct {
	next  http.RoundTripper
	match func(*http.Request) bool
	then  func()
	once  sync.Once
}

func (a *afterFirst) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := a.next.RoundTrip(request)
	if a.match(request) {
		a.once.Do(a.then)
	}
	return response, err
}

// The writes of one pass can outlast a token too. Here o/r's token enters its last minute right
// after the pass has updated the first of o/r's two checks, so the second carries a new one.
func TestEveryUpdateOfAPassUsesATokenThatStillHolds(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x, start := tokensOnTheClock(t)
	h := x.h
	h.Evaluator.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: &afterFirst{
		next: http.DefaultTransport,
		match: func(r *http.Request) bool {
			return r.Method == http.MethodPatch && strings.HasPrefix(githubtest.Path(r.URL.EscapedPath()), "/repos/"+mergewindowtest.Repo+"/check-runs/")
		},
		then: func() { h.Clock.Set(start.Add(59*time.Minute + time.Second)) },
	}}))
	h.Pass()
	x.grow(mergewindowtest.Repo)
	x.loading = func(repo string) {
		if repo == "o/s" {
			h.Clock.Set(start.Add(58*time.Minute + 55*time.Second))
			x.loading = nil
		}
	}
	seen := len(h.Posted())
	h.Pass()
	var tokens []string
	for _, p := range h.Posted()[seen:] {
		if p.Method == http.MethodPatch && (p.Head == x.heads[1] || p.Head == x.heads[2]) {
			tokens = append(tokens, p.Token)
		}
	}
	if len(tokens) != 2 {
		t.Fatalf("the second pass updated %d checks in o/r, want 2", len(tokens))
	}
	if tokens[1] == tokens[0] {
		t.Fatal("the second update carried the token of the first, which ends within the minute")
	}
}

// A pass groups its repositories by the installation of each one's check token, and GitHub's
// client forgets the installation of a token that has ended (TokenScope). So the pass reads each
// token again where it groups the repositories and mints a new one there for a token that has
// ended, and the repository stays in its installation's group: none of its checks goes out before
// the other repositories of that installation are judged. Here o/r's token ends while o/r loads.
// The evaluator takes a client of its own before that pass, as another process's would be, which
// knows the installation of no token of the first pass.
func TestAPassGroupsARepositoryWhoseTokenEndedWithItsInstallation(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x, start := tokensOnTheClock(t)
	h := x.h
	h.Pass()
	head := x.push(1)
	x.grow("o/s")
	x.seventySecondsLeft(start)
	h.Evaluator.GitHub = h.GitHubClient()
	x.loading = func(repo string) {
		if repo == mergewindowtest.Repo {
			h.Clock.Advance(80 * time.Second)
			x.loading = nil
		}
	}
	seen, before := len(h.Posted()), -1
	x.onceJudged("o/s", func() { before = len(h.Posted()) - seen })
	h.Pass()
	if before != 0 {
		t.Fatalf("%d checks went out before o/s was judged (-1: it was not judged), want none", before)
	}
	if x.writesSince(seen, head) == 0 {
		t.Fatal("the pass created no check at #1's new head")
	}
}

// A repository whose check token has ended by the time the pass groups the repositories, while a
// stored mint retry time holds its mint, is held until that time, as at the start of a pass: the
// pass judges it no more, mints nothing for it and sends none of its checks, even when that time
// ends during the pass. Here o/r's token ends while o/r loads, the retry time of another replica's
// refused mint is stored to end two minutes after the token, and the first judgement of the pass
// takes the clock past it. The next pass sends o/r's check with a new token.
// Negative control: judging o/r in a group of its own, as before, mints its token once the retry
// time has ended and sends its check before o/s is judged, and the test fails.
func TestAPassHoldsARepositoryWhoseTokenEndedInsideAStoredMintRetry(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x, start := tokensOnTheClock(t)
	h := x.h
	h.Pass()
	head := x.push(1)
	x.grow("o/s")
	x.seventySecondsLeft(start)
	retry := start.Add(time.Hour + 2*time.Minute)
	h.Exec(`update merge_window_passes set mint_retry_at = $2 where repo = $1`, mergewindowtest.Repo, retry)
	x.loading = func(repo string) {
		if repo == mergewindowtest.Repo {
			h.Clock.Advance(80 * time.Second)
			x.loading = nil
		}
	}
	seen, before, moved := len(h.Posted()), -1, false
	h.Evaluator.OnEvaluation = func(_ context.Context, judged string, _ mergewindow.Snapshot, _ mergewindow.Evaluation) {
		if !moved {
			moved = true
			h.Clock.Set(retry.Add(time.Second))
		}
		if judged == "o/s" {
			before = len(h.Posted()) - seen
		}
	}
	mints := h.GitHub.CheckMints(mergewindowtest.Repo)
	h.Pass()
	h.Evaluator.OnEvaluation = nil
	if before != 0 {
		t.Fatalf("%d checks went out before o/s was judged (-1: it was not judged), want none", before)
	}
	if got := x.writesSince(seen, head, x.heads[2]); got != 0 {
		t.Fatalf("the pass sent %d checks of o/r, whose token had ended inside the stored mint retry time when the pass grouped the repositories, want none", got)
	}
	if got := h.GitHub.CheckMints(mergewindowtest.Repo) - mints; got != 0 {
		t.Fatalf("the pass made %d Checks write mints for o/r, want none", got)
	}
	_, mintRetryAt, _ := mintState(t, h)
	requireTime(t, "o/r's mint retry time after the held pass", mintRetryAt, retry)
	h.Exec(`update merge_window_repositories set read_at = $1`, h.Clock.Now())
	h.Pass()
	if x.writesSince(seen, head) == 0 {
		t.Fatal("the pass after the stored mint retry time created no check at #1's new head")
	}
}

// A pass marks the one give-way mint of an unread gap where it groups the repositories too, so a
// token that ends between the start of the pass and the grouping gets that mint although a stored
// mint retry time holds the repository's other mints, as a pass that starts without a token does.
// Here o/r's token still holds seventy seconds when a pass starts long past the gap's bound, and
// ends while o/r loads; another replica's refused mint has stored a retry time half an hour ahead,
// and no replica has tried the gap's mint. Negative control: marking the give-way mint at the
// start of the pass alone, as before, holds o/r at the grouping until the stored retry time, and
// the test fails.
func TestAPassGivesWayWithATokenThatEndedAfterItsStart(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	g := newGapWindow(t, 0)
	h := g.h
	h.GitHub.DateTokensOn(h.Clock.Now)
	h.Pass()
	requireHeads(t, "the first pass", g.w, g.held+" action_required")
	h.Exec(`update merge_window_passes set mint_retry_at = $2 where repo = $1`, mergewindowtest.Repo, g.start.Add(time.Hour+30*time.Minute))
	h.Clock.Set(g.start.Add(58*time.Minute + 50*time.Second))
	load, loaded := h.Evaluator.Load, false
	h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		if !loaded {
			loaded = true
			h.Clock.Advance(80 * time.Second)
		}
		return load(ctx, repo, now)
	}
	mints := h.GitHub.CheckMints(mergewindowtest.Repo)
	h.Pass()
	if got := h.GitHub.CheckMints(mergewindowtest.Repo) - mints; got != 1 {
		t.Fatalf("the pass made %d Checks write mints for o/r, whose token ended after the pass started, want the one give-way mint of the gap", got)
	}
	_, mintRetryAt, giveWaySince := mintState(t, h)
	requireTime(t, "the gap whose give-way mint was tried", giveWaySince, g.read)
	if mintRetryAt != nil {
		t.Fatalf("the give-way mint that worked left the retry time %v, want none", mintRetryAt)
	}
}

// A pass reads back each write of its own that got no clear answer before it plans the next writes
// at that head, and that read needs a token that still holds too. Here GitHub answers o/r's create
// at #1's new head with a 502, and in the next pass o/r's token enters its last minute while o/r
// is judged, so the pass renews the token before the read. Where GitHub refuses the new token, the
// pass reads nothing with the old one and writes nothing in o/r, which waits for the retry time of
// the refused mint, and o/s's checks still go out.
func TestAPassReadsBackAnUnclearWriteWithATokenThatStillHolds(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("refused %t", refused), func(t *testing.T) {
			t.Parallel()
			x, start := tokensOnTheClock(t)
			h := x.h
			recorder := &requestRecorder{}
			h.Evaluator.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: recorder}))
			h.Pass()
			old := x.firstToken(t)
			head := x.push(1)
			h.GitHub.RefuseWrites(http.MethodPost, http.StatusBadGateway, 1)
			h.Pass()
			var unresolved int
			if err := h.Store.Pool.QueryRow(t.Context(), `select count(*) from merge_window_post_attempts where repo = $1 and head_sha = $2 and unresolved`,
				mergewindowtest.Repo, head).Scan(&unresolved); err != nil || unresolved != 1 {
				t.Fatalf("the create at #1's new head left %d unresolved attempts (%v), want one", unresolved, err)
			}
			x.grow(mergewindowtest.Repo, "o/s")
			x.seventySecondsLeft(start)
			x.onceJudged(mergewindowtest.Repo, func() {
				h.Clock.Advance(20 * time.Second)
				if refused {
					h.GitHub.RefuseCheckMints(mergewindowtest.Repo, http.StatusBadGateway, 100)
				}
			})
			requests, seen, attempts := len(recorder.requests()), len(h.Posted()), x.attempts(t)
			h.Pass()
			var reads, withOld int
			for _, r := range recorder.requests()[requests:] {
				if r.method != http.MethodGet || !strings.HasPrefix(r.path, "/repos/"+mergewindowtest.Repo+"/") || !strings.Contains(r.path, "/check-runs") {
					continue
				}
				reads++
				if r.token == old || !h.GitHub.Minted(r.token) {
					withOld++
				}
			}
			if !refused {
				if reads == 0 || withOld != 0 {
					t.Fatalf("the pass read o/r's check runs %d times, %d of them with the token of the first pass, which ends within the minute, or one the fake did not mint; want a read with a new token", reads, withOld)
				}
				return
			}
			if reads != 0 {
				t.Fatalf("after GitHub refused a new token the pass read o/r's check runs %d times, %d of them with the token of the first pass, which ends within the minute; want no read", reads, withOld)
			}
			x.requireRefusedRenewal(t, seen, attempts, x.heads[1], x.heads[2], head)
		})
	}
}

// A pass reads back each head's writes that got no clear answer with a token that still holds at
// that head, since the reads of many heads can outlast the rest of a token. Here GitHub answers
// o/r's creates at two new heads with a 502, and in the next pass o/r's token enters its last
// minute right after the pass has read back the first of the two heads, so the reads of the second
// carry a new token. Negative control: one token for the reads of every head, as before, reads the
// second head with the token that ends within the minute, and the test fails.
func TestAPassRenewsItsTokenBeforeEachHeadItReadsBack(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x, start := tokensOnTheClock(t)
	h := x.h
	recorder := &requestRecorder{}
	var armed atomic.Bool
	h.Evaluator.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: &afterFirst{
		next: recorder,
		match: func(r *http.Request) bool {
			return armed.Load() && r.Method == http.MethodGet && r.URL.Query().Get("filter") == "all" &&
				strings.HasPrefix(githubtest.Path(r.URL.EscapedPath()), "/repos/"+mergewindowtest.Repo+"/commits/")
		},
		then: func() { h.Clock.Set(start.Add(59*time.Minute + time.Second)) },
	}}))
	h.Pass()
	first := x.firstToken(t)
	heads := []string{x.push(1), x.push(2)}
	h.GitHub.RefuseWrites(http.MethodPost, http.StatusBadGateway, 2)
	h.Pass()
	var unclear int
	if err := h.Store.Pool.QueryRow(t.Context(), `select count(distinct head_sha) from merge_window_post_attempts where repo = $1 and head_sha = any($2::text[]) and unresolved`,
		mergewindowtest.Repo, heads).Scan(&unclear); err != nil || unclear != 2 {
		t.Fatalf("the creates at the two new heads left unresolved attempts at %d of them (%v), want both", unclear, err)
	}
	x.grow(mergewindowtest.Repo)
	x.seventySecondsLeft(start)
	armed.Store(true)
	requests := len(recorder.requests())
	h.Pass()
	var order []string
	tokens := map[string][]string{}
	for _, r := range recorder.requests()[requests:] {
		rest, ok := strings.CutPrefix(r.path, "/repos/"+mergewindowtest.Repo+"/commits/")
		if r.method != http.MethodGet || !ok || !strings.HasSuffix(rest, "/check-runs") {
			continue
		}
		head := strings.TrimSuffix(rest, "/check-runs")
		if _, read := tokens[head]; !read {
			order = append(order, head)
		}
		tokens[head] = append(tokens[head], r.token)
	}
	if len(order) != 2 {
		t.Fatalf("the pass read back %d heads of o/r, want the two new ones", len(order))
	}
	if slices.ContainsFunc(tokens[order[0]], func(token string) bool { return token != first }) {
		t.Fatal("the pass read back the first head with a token other than the first pass's, which still had seventy seconds")
	}
	for _, token := range tokens[order[1]] {
		if token == first || !h.GitHub.Minted(token) {
			t.Fatalf("the pass read back the second head with the token it read the first with, which ends within the minute (%t), or with one the fake did not mint", token == first)
		}
	}
}
