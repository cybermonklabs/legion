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
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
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

// While the repository gives way, a new pull request can change existing summaries without
// changing the title or conclusion. Once the unread time moves, each run's title is patched.
// Negative control: patching every changed summary, as before, patches #1's and #2's runs when #3
// comes, and the test fails.
func TestEvaluatorPatchesNoGiveWaySummaryAlone(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	w := &writes{h: h}
	one, two, three := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	since := h.Clock.Now().Add(-time.Hour).Truncate(time.Second)
	later := since.Add(10 * time.Minute)
	givesWay := func(at time.Time, prs ...mergewindow.PullRequest) mergewindow.Snapshot {
		s := windowAt(h.Origin.SHA("main"), prs...)
		s.Repo, s.Unread, s.GiveWay = mergewindowtest.Repo, "GitHub not read since "+at.UTC().Format(time.RFC3339), true
		return s
	}
	before := givesWay(since, pull(1, issueAt("ACME", 30), atHead(one)), pull(2, issueAt("ACME", 20), atHead(two)))
	after := before
	after.PullRequests = windowAt(before.BaseSHA, append(slices.Clone(before.PullRequests),
		pull(3, issueAt("ACME", 10), atHead(three)))...).PullRequests
	// The premise: #3 changes #1's and #2's summaries, and neither their conclusion nor their title.
	for _, n := range []int{1, 2} {
		was, _ := verdictOf(t, mergewindow.Evaluate(before, nil).Heads, n)
		is, _ := verdictOf(t, mergewindow.Evaluate(after, nil).Heads, n)
		if is.Summary == was.Summary || is.Title != was.Title || is.Conclusion != was.Conclusion {
			t.Fatalf("#%d's give-way went from %s %q to %s %q, summary changed %v; want only its summary to change",
				n, was.Conclusion, was.Title, is.Conclusion, is.Title, is.Summary != was.Summary)
		}
	}
	s := before
	h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
	h.Pass()
	requireReadGapWrites(t, w, "the repository gives way", http.MethodPost, since, one, two)
	s = after
	h.Pass()
	requireReadGapWrites(t, w, "#3 arrives while the repository gives way", http.MethodPost, since, three)
	s = givesWay(later, after.PullRequests...)
	h.Pass()
	requireReadGapWrites(t, w, "the unread time moves", http.MethodPatch, later, one, two, three)
}

// When an installation's hour has fewer check writes left than its changes, the changes that free
// a pull request post first, and the holds no freed pull request causes wait behind them: here
// two checks that could not judge #4 and #5, whose Dispatch issues were not read, and three successes, #1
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
	h.Evaluator.Load = func(_ context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		return liveWindow(repo, h.Origin.SHA("main"),
			now,
			pull(1, issueAt("ACME", 10), atHead(head("e")), failedChecks), pull(2, issueAt("ACME", 20), atHead(head("d")), failedChecks),
			pull(3, issueAt("ACME", 30), atHead(head("c")), failedChecks),
			pull(4, unread(4), atHead(head("a")), failedChecks), pull(5, unread(5), atHead(head("b")), failedChecks)), nil
	}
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
	if got, want := posts(), []string{"POST success #3 (place 30)", "POST action_required #4", "POST action_required #5"}; !slices.Equal(got, want) {
		t.Fatalf("the retry posted\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

// When an installation's hour has fewer check writes left than its changes, the first run at a head
// with no run posts before every run that changes the conclusion posted at another head, whatever
// the delivery ranks, and after the two writes that go first: a hold that revokes a posted pass and
// a merge group's run. #1 to #5, at places 10 to 50 on the board, are Not judged while their
// required checks are unread, which posts as action_required; the second case records those runs as
// the failure that an older version posted. #6, whose Dispatch issue is not read, is Not judged
// too, and its run is recorded as the pass that an earlier verdict posted. Then the checks of #1 to
// #5 are read with ci-ok failed, which turns each verdict to a success that clears its red run; #6
// stays Not judged, which revokes its recorded pass; a merge group enters the queue; and #7 and #8
// open with no Dispatch issue, so they rank below every pull request with one: #7 passes and #8 is
// Not judged. ci-ok failed or is unread at each head of higher rank than #7 and #8, so no pull
// request holds them. With four writes left the pass posts #6's hold, the group's run, #7's
// success and #8's hold; the retry, once the hour frees, posts the five clearing successes by rank.
// Negative control: posting the clearing successes before the first runs, as before, spends the
// last two writes on #1's and #2's successes, so #7 and #8 get no run in the pass, and the test
// fails.
func TestEvaluatorPostsAFirstRunBeforeTheChangedRunsOfOtherHeads(t *testing.T) {
	t.Parallel()
	for _, recorded := range []string{"action_required", "failure"} {
		t.Run(recorded, func(t *testing.T) {
			t.Parallel()
			postsTheFirstRunsBeforeTheChangedRuns(t, recorded)
		})
	}
}

func postsTheFirstRunsBeforeTheChangedRuns(t *testing.T, recorded string) {
	t.Helper()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Evaluator.FactWait = -1
	w := &writes{h: h}
	base := h.Origin.SHA("main")
	head := func(n int) string { return fmt.Sprintf("%040x", n) }
	group := strings.Repeat("f", 40)
	label := map[string]string{group: "the merge group"}
	for n := 1; n <= 8; n++ {
		label[head(n)] = fmt.Sprintf("#%d", n)
	}
	noIssue := mergewindow.DeliveryRank{Known: true}
	old := make([]string, 0, 5)
	for n := 1; n <= 5; n++ {
		old = append(old, head(n))
	}
	var prs []mergewindow.PullRequest
	var queue []mergewindow.QueueEntry
	// open opens #1 to #5 at places 10 to 50 with checks, #6 with its Dispatch issue unread and ci-ok
	// failed, and then more.
	open := func(checks func(*mergewindow.PullRequest), more ...mergewindow.PullRequest) {
		prs = nil
		for n := 1; n <= 5; n++ {
			prs = append(prs, pull(n, issueAt("ACME", 10*n), atHead(head(n)), checks))
		}
		prs = append(prs, pull(6, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #6"}, atHead(head(6)), failedChecks))
		prs = append(prs, more...)
	}
	open(unreadChecks)
	h.Evaluator.Load = func(_ context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		s := liveWindow(repo, base, now, prs...)
		for _, entry := range queue {
			s.MergeGroups = append(s.MergeGroups, entry.Group)
		}
		s.Queue = queue
		return s, nil
	}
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
	h.Pass()
	requirePosts("the pass while #1 to #5's required checks are unread", "POST action_required #1", "POST action_required #2",
		"POST action_required #3", "POST action_required #4", "POST action_required #5", "POST action_required #6")
	if n := h.Exec(`update merge_window_verdicts set conclusion = $1 where head_sha = any($2)`, recorded, old).RowsAffected(); n != 5 {
		t.Fatalf("recorded the runs of #1 to #5 as %s in %d rows, want five", recorded, n)
	}
	if n := h.Exec(`update merge_window_verdicts set conclusion = 'success' where head_sha = $1`, head(6)).RowsAffected(); n != 1 {
		t.Fatalf("recorded the run of #6 as a pass in %d rows, want one", n)
	}
	open(failedChecks, pull(7, noIssue, atHead(head(7)), failedChecks), pull(8, noIssue, atHead(head(8)), unreadChecks))
	queue = []mergewindow.QueueEntry{{Group: group, Position: 1}}
	spendHourBut(t, h, 4)
	h.Pass()
	requirePosts("the pass with four writes left in the hour",
		"POST action_required #6", "POST success the merge group", "POST success #7", "POST action_required #8")
	h.Clock.Advance(time.Minute)
	h.Pass()
	requirePosts("the retry once the hour frees", "POST success #1", "POST success #2", "POST success #3", "POST success #4", "POST success #5")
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
	h.Evaluator.Load = func(_ context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		return liveWindow(repo, base, now, prs[repo]...), nil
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
		conclusion, hold       string
	}{
		{name: "held_by_the_pull_request_it_frees", pFile: "s.txt", conclusion: "failure", hold: "Held by #2"},
		{name: "waiting_for_the_queue_cap_place_it_takes", pFile: "p.txt", queueCap: 1, conclusion: "failure", hold: "Waiting for the queue cap: "},
		{name: "not_judged_against_the_pull_request_it_frees", pFile: "s.txt", unanswered: true, conclusion: "action_required", hold: "Not judged: #1 waits for its conflict with #2"},
		{name: "held_after_its_first_success_lost_its_answer", pFile: "s.txt", lostAnswer: true, conclusion: "failure", hold: "Held by #2"},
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
					if p.Head == x.p && strings.HasPrefix(p.Title, row.hold) {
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
			requirePosts("Q's approval with one write left in the hour", "POST "+row.conclusion+" P "+row.hold)
			h.Clock.Advance(time.Minute)
			h.Pass()
			requirePosts("the retry once the hour frees", "POST success Q "+freeTitle(2))
		})
	}
}

func TestEvaluatorRelabelsANonpassingRunAfterAcknowledgingAMergeGroup(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	for _, row := range []struct {
		previous      string
		confirmed     bool
		first, second string
	}{
		{previous: "failure", confirmed: true, first: "success", second: "action_required"},
		{previous: "success", confirmed: true, first: "action_required", second: "success"},
		{previous: "failure", first: "action_required", second: "success"},
	} {
		t.Run(fmt.Sprintf("%s_confirmed_%t", row.previous, row.confirmed), func(t *testing.T) {
			t.Parallel()
			h := mergewindowtest.NewHarness(t, storetest.Open(t))
			h.Evaluator.FactWait = -1
			p := strings.Repeat("a", 40)
			group := strings.Repeat("f", 40)
			s := mergewindow.Snapshot{
				Repo:           mergewindowtest.Repo,
				DefaultBranch:  "main",
				BaseSHA:        h.Origin.SHA("main"),
				RequiredChecks: []string{"ci-ok", checknames.MergeWindowCheck},
				PullRequests: []mergewindow.PullRequest{
					pull(1, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #1"}, atHead(p), failedChecks),
				},
				MergeGroups: []string{group},
				Queue:       []mergewindow.QueueEntry{{Group: group, Position: 1}},
			}
			h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
			h.Exec(`insert into merge_window_verdicts
				(repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at, confirmed)
				values ($1, $2, 77, $3, 'previous verdict', '', $4, $5)`,
				mergewindowtest.Repo, p, row.previous, h.Clock.Now(), row.confirmed)
			spendHourBut(t, h, 1)
			w := &writes{h: h}
			h.Pass()
			head := group
			next := p
			if row.first == "action_required" {
				head, next = p, group
			}
			got := w.since()
			if len(got) != 1 || got[0].Head != head || got[0].Conclusion != row.first || got[0].Method != http.MethodPost {
				t.Fatalf("with a previous %s and one write left, posted %+v, want %s at %s", row.previous, got, row.first, head)
			}
			h.Clock.Advance(time.Minute)
			h.Pass()
			got = w.since()
			if len(got) != 1 || got[0].Head != next || got[0].Conclusion != row.second || got[0].Method != http.MethodPost {
				t.Fatalf("after the hour freed, posted %+v, want %s at %s", got, row.second, next)
			}
		})
	}
}

func TestEvaluatorKeepsWriteBudgetForAMergeGroupAfterAnUnreadRelabel(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Evaluator.FactWait = -1
	head, group := strings.Repeat("a", 40), strings.Repeat("f", 40)
	base := h.Origin.SHA("main")
	s := mergewindow.Snapshot{
		Repo: mergewindowtest.Repo, DefaultBranch: "main", BaseSHA: base,
		RequiredChecks: []string{"ci-ok", checknames.MergeWindowCheck},
		// windowAt records #1's GitHub readiness at the snapshot's base, so its ci-ok failure is
		// read and its Dispatch issue is the one fact the relabel waits for.
		PullRequests: windowAt(base, pull(1, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #1"}, atHead(head), failedChecks)).PullRequests,
	}
	h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
	const oldTitle = "Not judged: the code owners of #1"
	gh := h.GitHubClient()
	token, _, err := gh.RepositoryChecksToken(t.Context(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	run, err := gh.CreateCheckRun(t.Context(), token, "o", "r", githubapp.CheckRunPost{
		Name: checknames.MergeWindowCheck, HeadSHA: head, Conclusion: "failure", Title: oldTitle,
		Summary: "GitHub did not return the changed files.",
	})
	if err != nil {
		t.Fatal(err)
	}
	h.Exec(`insert into merge_window_verdicts
		(repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at, confirmed)
		values ($1, $2, $3, 'failure', $4, '', $5, true)`,
		mergewindowtest.Repo, head, run, oldTitle, h.Clock.Now())
	h.Exec(`insert into merge_window_post_attempts (installation, attempted_at)
		select 'installation:1', $1 from generate_series(1, 479)`, h.Clock.Now().Add(-59*time.Minute))
	assertAttempts := func(want int) {
		t.Helper()
		var got int
		if err := h.Store.Pool.QueryRow(t.Context(), `select count(*) from (
			select attempted_at from merge_window_post_attempts where installation = 'installation:1'
			union all
			select attempted_at from check_run_post_attempts where installation = 'installation:1'
		) writes where attempted_at > $1`, h.Clock.Now().Add(-time.Hour)).Scan(&got); err != nil || got != want {
			t.Fatalf("installation has %d hourly writes, want %d, err %v", got, want, err)
		}
	}
	w := &writes{h: h}
	w.since()
	h.Pass()
	before := w.since()

	h.Clock.Advance(30 * time.Second)
	s.MergeGroups = []string{group}
	s.Queue = []mergewindow.QueueEntry{{Group: group, Position: 1}}
	h.Pass()
	got := w.since()
	if len(got) != 1 || got[0].Head != group || got[0].Conclusion != "success" || got[0].Method != http.MethodPost {
		t.Fatalf("writes before the group was due = %+v, writes with the group due = %+v, want the group's success at the last hourly slot", before, got)
	}
	if len(before) != 0 {
		t.Fatalf("the window spent %d writes on an unread relabel above its half budget", len(before))
	}
	if published := requireLatestPublication(t, h, head, "failure", oldTitle); published.ID != run {
		t.Fatalf("held publication = %+v, want the original run %d", published, run)
	}
	assertAttempts(480)
	h.Clock.Advance(time.Minute)
	h.Pass()
	w.require(t, "after the older writes expire", create(head, "action_required", "Not judged: #1 waits for its Dispatch issue"))
}
