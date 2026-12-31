package mergewindow_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// spendHourBut leaves left of the installation's hourly check writes, counting the attempts already
// made, by spending the rest 59 minutes ago, so the hour frees them a minute from now, before any
// read the window judges by grows stale (GitHubReadBound).
func spendHourBut(t *testing.T, h *mergewindowtest.Harness, left int) {
	t.Helper()
	var made int
	if err := h.Store.Pool.QueryRow(t.Context(), `select count(*) from merge_window_post_attempts where installation = 'installation:1'`).Scan(&made); err != nil {
		t.Fatalf("count the hour's check writes: %v", err)
	}
	h.Exec(`insert into merge_window_post_attempts (installation, attempted_at)
		select 'installation:1', $1 from generate_series(1, $2)`, h.Clock.Now().Add(-59*time.Minute), mergewindow.PostsPerHour-made-left)
}

// While the repository gives way, a pull request that comes changes the summary of each head that
// gives way, which names every conflict question the window could not ask, and nothing else of its
// run: the conclusion stays success and the title names the same unread time. #1 and #2 give way;
// #3 comes, ranked above both and ready, and adds a question to each of their summaries, so only
// #3's head gets a run. When the unread time moves, the title does, and each run is patched.
// Negative control: patching every changed summary, as before, patches #1's and #2's runs when #3
// comes, and the test fails.
func TestEvaluatorPatchesNoGiveWaySummaryAlone(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	w := &writes{h: h}
	one, two, three := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	const since, later = "GitHub not read since 2026-12-20T10:29:59Z", "GitHub not read since 2026-12-20T11:40:00Z"
	givesWay := func(unread string, prs ...mergewindow.PullRequest) mergewindow.Snapshot {
		return mergewindow.Snapshot{Repo: mergewindowtest.Repo, DefaultBranch: "main", BaseSHA: h.Origin.SHA("main"),
			RequiredChecks: []string{"ci-ok"}, Unread: unread, GiveWay: true, PullRequests: prs}
	}
	before := givesWay(since, pull(1, issueAt("ACME", 30), atHead(one)), pull(2, issueAt("ACME", 20), atHead(two)))
	after := before
	after.PullRequests = append(slices.Clone(before.PullRequests), pull(3, issueAt("ACME", 10), atHead(three)))
	// The premise: #3 changes #1's and #2's summaries, and neither their conclusion nor their title.
	for _, n := range []int{1, 2} {
		was, _ := verdictOf(t, mergewindow.Evaluate(before, nil).Heads, n)
		is, _ := verdictOf(t, mergewindow.Evaluate(after, nil).Heads, n)
		if is.Summary == was.Summary || is.Title != was.Title || is.Conclusion != was.Conclusion || is.Title != gaveWayPrefix+since {
			t.Fatalf("#%d's give-way went from %s %q to %s %q, summary changed %v; want only its summary to change",
				n, was.Conclusion, was.Title, is.Conclusion, is.Title, is.Summary != was.Summary)
		}
	}
	s := before
	h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
	h.Pass()
	w.require(t, "the repository gives way", create(one, "success", gaveWayPrefix+since), create(two, "success", gaveWayPrefix+since))
	s = after
	h.Pass()
	w.require(t, "#3 comes while the repository gives way", create(three, "success", gaveWayPrefix+since))
	s = givesWay(later, after.PullRequests...)
	h.Pass()
	w.require(t, "the unread time moves", retitle(one, gaveWayPrefix+later), retitle(two, gaveWayPrefix+later), retitle(three, gaveWayPrefix+later))
}

// When an installation's hour has fewer check writes left than its changes, the changes that free
// a pull request post first, and the holds no freed pull request causes wait behind them: here
// two Not judged failures, #4 and #5, whose Dispatch issues were not read, and three successes, #1
// to #3 at places 10 to 30 on the board. No pull request is ready (ci-ok failed at each head), so
// none holds another. With two writes left the pass posts places 10 and 20; the retry, once the
// hour frees, posts the deferred place 30 first and then the two holds. The holds' heads sort first
// and the places run against their heads, so neither order alone gives the posts.
// Negative control: posting failures first, as before, posts #4's and #5's holds in the two
// writes, and the test fails.
func TestEvaluatorPostsFreeingChangesFirst(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Evaluator.FactWait = -1
	w := &writes{h: h}
	head := func(digit string) string { return strings.Repeat(digit, 40) }
	label := map[string]string{head("a"): "#4", head("b"): "#5", head("c"): "#3 (place 30)", head("d"): "#2 (place 20)", head("e"): "#1 (place 10)"}
	unread := func(n int) mergewindow.DeliveryRank {
		return mergewindow.DeliveryRank{Unread: fmt.Sprintf("the Dispatch issue of #%d", n)}
	}
	s := mergewindow.Snapshot{Repo: mergewindowtest.Repo, DefaultBranch: "main", BaseSHA: h.Origin.SHA("main"), RequiredChecks: []string{"ci-ok"},
		PullRequests: []mergewindow.PullRequest{
			pull(1, issueAt("ACME", 10), atHead(head("e")), failedChecks), pull(2, issueAt("ACME", 20), atHead(head("d")), failedChecks),
			pull(3, issueAt("ACME", 30), atHead(head("c")), failedChecks),
			pull(4, unread(4), atHead(head("a")), failedChecks), pull(5, unread(5), atHead(head("b")), failedChecks),
		}}
	h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
	spendHourBut(t, h, 2)
	posts := func() []string {
		var lines []string
		for _, p := range w.since() {
			lines = append(lines, p.Method+" "+p.Conclusion+" "+label[p.Head])
		}
		return lines
	}
	h.Pass()
	if got, want := posts(), []string{"POST success #1 (place 10)", "POST success #2 (place 20)"}; !slices.Equal(got, want) {
		t.Fatalf("the pass with two writes left in the hour posted\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	h.Clock.Advance(time.Minute)
	h.Pass()
	if got, want := posts(), []string{"POST success #3 (place 30)", "POST failure #4", "POST failure #5"}; !slices.Equal(got, want) {
		t.Fatalf("the retry posted\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

// When an installation's hour has fewer check writes left than its changes, a success that clears
// a failure posted at the same head posts before every other new verdict, whatever the delivery
// rank of its pull request. #1 has no Dispatch issue, so it ranks below every issue. While its code
// owners are unread it is Not judged, and that failure posts. Then its code owners are read, which
// turns its verdict to a success, and #2 opens at place 10 on the board with ci-ok failed, so its
// new success holds nothing. With one write left the pass posts #1's success; the retry, once the
// hour frees, posts #2's.
// Negative control: ordering the creates by delivery rank alone, as before, posts #2's success in
// the one write and leaves #1's failure standing, and the test fails.
func TestEvaluatorPostsASuccessThatClearsAPostedFailureFirst(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Evaluator.FactWait = -1
	w := &writes{h: h}
	unranked, ranked := strings.Repeat("a", 40), strings.Repeat("b", 40)
	label := map[string]string{unranked: "#1 (no Dispatch issue)", ranked: "#2 (place 10)"}
	noIssue := mergewindow.DeliveryRank{Known: true}
	codeOwnersUnread := func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadCodeOwners} }
	snapshot := func(prs ...mergewindow.PullRequest) mergewindow.Snapshot {
		return mergewindow.Snapshot{Repo: mergewindowtest.Repo, DefaultBranch: "main", BaseSHA: h.Origin.SHA("main"),
			RequiredChecks: []string{"ci-ok"}, PullRequests: prs}
	}
	s := snapshot(pull(1, noIssue, atHead(unranked), codeOwnersUnread))
	h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
	posts := func() []string {
		var lines []string
		for _, p := range w.since() {
			line := p.Method + " " + p.Conclusion + " " + label[p.Head]
			if p.Conclusion == "failure" {
				line += " " + p.Title
			}
			lines = append(lines, line)
		}
		return lines
	}
	requirePosts := func(step string, want ...string) {
		t.Helper()
		if got := posts(); !slices.Equal(got, want) {
			t.Fatalf("%s posted\n  %s\nwant\n  %s", step, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
		}
	}
	h.Pass()
	requirePosts("the pass while #1's code owners are unread", "POST failure #1 (no Dispatch issue) Not judged: #1 waits for changed files or CODEOWNERS data for it")
	s = snapshot(pull(1, noIssue, atHead(unranked)), pull(2, issueAt("ACME", 10), atHead(ranked), failedChecks))
	spendHourBut(t, h, 1)
	h.Pass()
	requirePosts("the pass with one write left in the hour", "POST success #1 (no Dispatch issue)")
	h.Clock.Advance(time.Minute)
	h.Pass()
	requirePosts("the retry once the hour frees", "POST success #2 (place 10)")
}

// A create that the installation's hour refuses ends the pass's writes in every repository of that
// installation that still has writes to send, not only in its own, so a write ordered after it
// cannot take an attempt that the hour frees a moment later. o/q, o/r and o/s are of one
// installation, each with one new success: o/s's #1 at place 5, o/r's #1 at place 10 and o/q's #1
// at place 20, so they post in that order though the pass judges o/q first. With one write left in
// the hour the pass posts o/s's success, tries o/r's, which the hour refuses, and tries nothing of
// o/q. o/s, with nothing left to send, completes its pass; o/r and o/q each count their success as
// deferred and keep their input pending until the same retry time.
// Negative controls: stopping only the refused write's repository, as before, tries o/q's success
// too, which logs a second refusal; stopping o/s as well leaves its pass incomplete. Either fails
// the test.
func TestEvaluatorPostOrderEndsTheInstallationsWritesAtARefusal(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Evaluator.FactWait = -1
	base := h.Origin.SHA("main")
	first := strings.Repeat("c", 40)
	prs := map[string][]mergewindow.PullRequest{
		"o/s": {pull(1, issueAt("ACME", 5), atHead(first), failedChecks)},
		"o/r": {pull(1, issueAt("ACME", 10), atHead(strings.Repeat("a", 40)), failedChecks)},
		"o/q": {pull(1, issueAt("ACME", 20), atHead(strings.Repeat("b", 40)), failedChecks)},
	}
	h.Evaluator.Repos = []string{"o/q", "o/r", "o/s"}
	h.Evaluator.Load = func(_ context.Context, repo string, _ time.Time) (mergewindow.Snapshot, error) {
		return mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: base, RequiredChecks: []string{"ci-ok"}, PullRequests: prs[repo]}, nil
	}
	spendHourBut(t, h, 1)
	var logged logtest.Buffer
	h.Evaluator.Log = slog.New(slog.NewJSONHandler(&logged, nil))
	h.Pass()
	if posted := h.Posted(); len(posted) != 1 || posted[0].Head != first {
		t.Fatalf("the pass with one write left in the hour posted %+v, want o/s's success alone", posted)
	}
	var refused []string
	deferred := map[string]any{}
	for _, record := range logtest.JSONLines(t, logged.String()) {
		switch record["msg"] {
		case "dispatch: merge window: check-write budget refused":
			refused = append(refused, fmt.Sprint(record["repository"]))
		case "dispatch: merge window pass":
			deferred[fmt.Sprint(record["repository"])] = record["deferred"]
		}
	}
	if !slices.Equal(refused, []string{"o/r"}) {
		t.Fatalf("the hour refused the writes of %q, want o/r's alone, the first after the last write:\n%s", refused, logged.String())
	}
	if deferred["o/s"] != float64(0) || deferred["o/r"] != float64(1) || deferred["o/q"] != float64(1) {
		t.Fatalf("the pass lines deferred %v, want none of o/s and one post of o/r and of o/q:\n%s", deferred, logged.String())
	}
	var completed, waiting bool
	if err := h.Store.Pool.QueryRow(t.Context(), `select
		(select pending = '' and completed <> '' and failures = 0 from merge_window_passes where repo = 'o/s'),
		(select bool_and(pending <> '' and retry_at is not null) and count(distinct retry_at) = 1 and count(*) = 2
			from merge_window_passes where repo in ('o/r', 'o/q'))`).Scan(&completed, &waiting); err != nil {
		t.Fatalf("read the passes: %v", err)
	}
	if !completed || !waiting {
		t.Fatalf("o/s's pass completed %v, and o/r's and o/q's wait pending for one retry time %v; want both", completed, waiting)
	}
}

// unansweringWorker is a conflict worker that answers every request 503, so each question a pass
// asks it stays unanswered.
func unansweringWorker(t *testing.T) *conflicts.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "the worker is down", http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	return conflicts.NewClient(server.URL, server.Client())
}

// A hold that revokes a pass at GitHub posts before the changes of its repository that free a pull
// request, so GitHub never shows passing both a pull request just freed and one that change now
// holds. P (#1) passes; Q (#2), ranked above P, is approved, which frees Q and turns P's pass into
// a hold of one of three kinds: held by Q, whose change conflicts with P's; waiting for the queue
// cap of 1, whose one place now goes to Q; or Not judged, the worker unable to say whether P's
// change conflicts with Q's. With one write left in the hour the pass posts P's hold and leaves
// Q's success; the retry, once the hour frees, posts Q's. In the last row GitHub takes P's first
// success but its answer is lost, so P has no posted row, only a write not yet settled, while
// GitHub shows P passing: its hold revokes that pass all the same.
// Negative controls: posting every freeing change before every hold posts Q's success in the one
// write while P still passes, and each row fails; putting a hold only before the freeing change of
// a holder its verdict names fails the queue cap's and the Not judged rows, which name none;
// counting as revoking only a hold at a head with a posted row fails the last row.
func TestEvaluatorPostsARevokingHoldBeforeItsRepositorysFreeingChanges(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	for _, row := range []struct {
		name string
		// pFile is the file P's change edits: s.txt, which Q's edits too, makes them conflict.
		pFile string
		// queueCap is o/r's queue cap, none at 0; unanswered is whether the worker answers no
		// question once P passes; lostAnswer is whether the answer to P's first create is lost.
		queueCap               int
		unanswered, lostAnswer bool
		// hold is the start of the title of P's hold.
		hold string
	}{
		{name: "held_by_the_pull_request_it_frees", pFile: "s.txt", hold: "Held by #2"},
		{name: "waiting_for_the_queue_cap_place_it_takes", pFile: "p.txt", queueCap: 1, hold: "Waiting for the queue cap: "},
		{name: "not_judged_against_the_pull_request_it_frees", pFile: "s.txt", unanswered: true, hold: "Not judged: #1 waits for its conflict with #2"},
		{name: "held_after_its_first_success_lost_its_answer", pFile: "s.txt", lostAnswer: true, hold: "Held by #2"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			x := newPairWith(t, row.pFile, true)
			x.h.Evaluator.FactWait = -1
			h, w := x.h, x.w
			if row.queueCap > 0 {
				// A cap applies where the base branch requires the window's own check.
				h.RequireChecks("ci-ok", checknames.MergeWindowCheck)
				caps, err := mergewindow.ParseQueueCaps(fmt.Sprintf("%s=%d", mergewindowtest.Repo, row.queueCap), []string{mergewindowtest.Repo})
				if err != nil {
					t.Fatal(err)
				}
				h.Evaluator.QueueCaps = caps
				h.Reconcile()
			}
			label := map[string]string{x.p: "P", x.q: "Q"}
			posts := func() []string {
				var lines []string
				for _, p := range w.since() {
					title := p.Title
					if p.Head == x.p && p.Conclusion == "failure" && strings.HasPrefix(p.Title, row.hold) {
						title = row.hold
					}
					lines = append(lines, p.Method+" "+p.Conclusion+" "+label[p.Head]+" "+title)
				}
				return lines
			}
			requirePosts := func(step string, want ...string) {
				t.Helper()
				if got := posts(); !slices.Equal(got, want) {
					t.Fatalf("%s posted\n  %s\nwant\n  %s", step, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
				}
			}
			if row.lostAnswer {
				h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.p, Conclusion: "success", LoseResponse: true})
			}
			h.Pass()
			requirePosts("the pass before Q is approved", "POST success P "+freeTitle(1))
			if row.lostAnswer {
				var rows int
				if err := h.Store.Pool.QueryRow(t.Context(), `select count(*) from merge_window_verdicts where head_sha = $1`, x.p).Scan(&rows); err != nil || rows != 0 {
					t.Fatalf("P's posted rows after its lost create = %d, %v; want none, the row's premise", rows, err)
				}
			}
			if row.unanswered {
				h.Evaluator.Worker = unansweringWorker(t)
			}
			spendHourBut(t, h, 1)
			h.Approve(2, x.q)
			h.Pass()
			requirePosts("Q's approval with one write left in the hour", "POST failure P "+row.hold)
			h.Clock.Advance(time.Minute)
			h.Pass()
			requirePosts("the retry once the hour frees", "POST success Q "+freeTitle(2))
		})
	}
}
