package mergewindow_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func factWaitRig(t *testing.T) *verdictRig {
	t.Helper()
	r := newVerdictRig(t)
	r.h.Clock = clocktest.New(r.h.Clock.Now().UTC().Truncate(time.Microsecond))
	r.h.Evaluator.Clock = r.h.Clock
	return r
}

func (r *verdictRig) later(d time.Duration) time.Time {
	r.h.Clock.Advance(d)
	r.h.Exec(`update merge_window_repositories set read_at = $1`, r.h.Clock.Now())
	return r.h.Pass()
}

func (r *verdictRig) requireNoRun(t *testing.T, step, head string) {
	t.Helper()
	if run, ok := r.h.GitHub.LatestCheckRun(head); ok {
		t.Fatalf("%s: the head has the check run %+v, want none", step, run)
	}
}

func (r *verdictRig) requireRun(t *testing.T, step, head, conclusion, title string) mergewindowtest.PostedCheckRun {
	t.Helper()
	run, ok := r.h.GitHub.LatestCheckRun(head)
	if !ok || run.Conclusion != conclusion || !strings.HasPrefix(run.Title, title) {
		t.Fatalf("%s: the head's check run is %+v (posted %t), want %s titled %q", step, run, ok, conclusion, title)
	}
	return run
}

func (r *verdictRig) requireNotJudged(t *testing.T, step string, n int, fact string) {
	t.Helper()
	if v, ok := r.verdict(t, n); !ok || v.Kind != mergewindow.NotJudged || len(v.Unread) == 0 || !strings.HasPrefix(v.Unread[0], fact) {
		t.Fatalf("%s: #%d's verdict is %+v (judged %t), want Not judged on %q", step, n, v, ok, fact)
	}
}

// A fact Dispatch has not read writes nothing to the check run until it has been missing for
// GitHubReadBound: a head with no check run gets none, a posted one stays, and the pass asks to run
// again at the moment the fact reaches the bound. Then the window posts Not judged. It holds for
// the pull request's own fact, the conflict worker's answer and the merge bot's facts here, and for
// another pull request's in TestTheBoundCountsForEachFactAlone.
//
// Fails where only a peer's fact waits: the window posts Not judged in the first pass.
func TestAMissingFactPostsNotJudgedOnlyAfterTheBound(t *testing.T) {
	t.Parallel()
	const bound = 15 * time.Minute

	t.Run("own_checks_unread", func(t *testing.T) {
		t.Parallel()
		r := factWaitRig(t)
		r.issue("ACME-1", "ACME", 1, "0010")
		head := r.h.Commit(r.base, "#1 edits s.txt", map[string]string{"s.txt": "#1\n"})
		r.h.OpenLinked(1, "ACME-1", head, "b1", "main")
		r.h.Approve(1, head)
		start := r.h.Clock.Now()
		r.h.Pass()
		r.requireNotJudged(t, "the first pass", 1, "the required checks of #1")
		r.requireNoRun(t, "the first pass", head)
		if due := r.later(bound - time.Second); due.IsZero() || due.After(start.Add(bound)) {
			t.Errorf("the pass a second before the bound asks to run again at %s, want no later than %s, when the fact reaches it", due, start.Add(bound))
		}
		r.requireNoRun(t, "a second before the bound", head)
		r.later(time.Second)
		unread := r.requireRun(t, "at the bound", head, "action_required", "Not judged: #1 waits for its required checks")

		r.h.Settle(1, head)
		r.h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.Mergeable = mergewindow.MergeableYes })
		r.pass(true)
		cleared := r.requireRun(t, "once its checks are read", head, "success", freeTitle(1))
		if cleared.ID <= unread.ID {
			t.Fatalf("recovery kept check run %d, want a new run after %d", cleared.ID, unread.ID)
		}
	})

	t.Run("the pull request's own fact, read in time", func(t *testing.T) {
		t.Parallel()
		r := factWaitRig(t)
		r.issue("ACME-1", "ACME", 1, "0010")
		head := r.h.Commit(r.base, "#1 edits s.txt", map[string]string{"s.txt": "#1\n"})
		r.h.OpenLinked(1, "ACME-1", head, "b1", "main")
		r.h.Approve(1, head)
		r.h.Pass()
		r.h.Settle(1, head)
		r.h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.Mergeable = mergewindow.MergeableYes })
		r.pass(true)
		r.requireRun(t, "once its checks are read", head, "success", freeTitle(1))
		if posted := r.h.Posted(); len(posted) != 1 {
			t.Errorf("the window posted %+v, want the success alone", posted)
		}
	})

	t.Run("the merge bot's facts, at a head with a check run", func(t *testing.T) {
		t.Parallel()
		r := factWaitRig(t)
		r.issue("ACME-1", "ACME", 1, "0010")
		head := r.open(1, "ACME-1", true, "s.txt")
		r.pass(true)
		before := r.requireRun(t, "the first pass", head, "success", freeTitle(1))
		r.h.Evaluator.Bot = botWithNoFacts{r.h.Evaluator.Bot}
		r.later(time.Second)
		r.requireNotJudged(t, "with the bot's facts unread", 1, "the merge bot's groups")
		if after := r.requireRun(t, "with the bot's facts unread", head, "success", freeTitle(1)); after.ID != before.ID {
			t.Errorf("the check run changed from %+v to %+v", before, after)
		}
		r.later(bound)
		r.requireRun(t, "at the bound", head, "action_required", "Not judged: #1 waits for the merge bot's groups")
	})

	t.Run("the conflict worker's answer", func(t *testing.T) {
		t.Parallel()
		r := factWaitRig(t)
		r.issue("ACME-1", "ACME", 1, "0010")
		r.issue("ACME-2", "ACME", 2, "0020")
		worker := r.h.Evaluator.Worker
		down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
		t.Cleanup(down.Close)
		r.h.Evaluator.Worker = conflicts.NewClient(down.URL, down.Client())
		top := r.open(1, "ACME-1", true, "s.txt")
		low := r.open(2, "ACME-2", true, "s.txt")
		r.pass(true)
		r.requireRun(t, "with the worker down", top, "success", freeTitle(1))
		r.requireNotJudged(t, "with the worker down", 2, "the conflict of #2 with #1")
		r.requireNoRun(t, "with the worker down", low)
		r.later(bound)
		r.requireRun(t, "with the worker down for the bound", low, "action_required", "Not judged: #2 waits for its conflict with #1")
		r.h.Evaluator.Worker = worker
		r.later(time.Minute)
		r.requireRun(t, "with the worker back", low, "failure", "Held by #1")
	})
}

func TestABaseConflictWithAnUnreadPeerWaitsForTheFactBound(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.RequireChecks("ci-ok")
	h.GitHub.ServePullReads()
	base := h.Origin.SHA("main")
	lower := h.Commit(base, "lower edits s", map[string]string{"s.txt": "lower\n"})
	subject := h.Commit(lower, "upper adds m", map[string]string{"m.txt": "upper\n"})
	peer := h.Commit(base, "peer edits s", map[string]string{"s.txt": "peer\n"})
	other := h.Commit(base, "another pull request", map[string]string{"r.txt": "other\n"})
	h.PushMain(base, h.Commit(base, "main adds m", map[string]string{"m.txt": "main\n"}))
	h.Issue("ACME-0", "ACME", 0, "0010")
	h.Issue("ACME-1", "ACME", 1, "0020")
	h.Issue("ACME-2", "ACME", 2, "0030")
	h.Issue("ACME-3", "ACME", 3, "0040")
	h.Open(1, "ACME-1", lower, "l1", "main")
	h.Deliver(map[string]any{"kind": "pr", "action": "opened", "number": "1", "head_sha": lower, "head_ref": "l1", "base_ref": "main", "draft": "false",
		"issue_key": "ACME-1", "title": "feat: pull request 1", "head_repo": mergewindowtest.Repo, "stack_read": "true"})
	h.Open(2, "ACME-2", subject, "l2", "l1")
	h.Stack(2, 5, "main")
	h.OpenLinked(3, "ACME-3", peer, "b3", "main")
	h.Open(4, "ACME-0", other, "b4", "main")
	for i, head := range []string{lower, subject, peer, other} {
		h.Approve(i+1, head)
		h.Settle(i+1, head)
	}
	var evaluated mergewindow.Evaluation
	h.Evaluator.OnEvaluation = func(_ context.Context, _ string, _ mergewindow.Snapshot, e mergewindow.Evaluation) {
		evaluated = e
	}
	w := &writes{h: h}
	h.Pass()
	old, present := h.GitHub.LatestCheckRun(subject)
	if !present || old.Conclusion != "success" {
		t.Fatalf("the advisory base conflict's starting verdict: %+v (present %t), want success", old, present)
	}
	_, oldVerdict := verdictOf(t, evaluated.Heads, 2)
	if oldVerdict.Kind != mergewindow.ConflictsWithBase {
		t.Fatalf("the fixture did not produce a base conflict for #2: %+v", oldVerdict)
	}
	w.since()
	h.Clock = clocktest.New(h.Clock.Now().UTC().Truncate(time.Microsecond))
	h.Evaluator.Clock = h.Clock
	h.Clock.Advance(time.Second)
	start := h.Clock.Now()
	h.Exec(`insert into pull_request_link_reads (repo, number, generation, due_at)
		values (lower($1), 3, nextval('pull_request_link_read_generations'), clock_timestamp())`, mergewindowtest.Repo)
	h.Pass()
	head, subjectVerdict := verdictOf(t, evaluated.Heads, 2)
	if head.Conclusion != "action_required" || subjectVerdict.Kind != mergewindow.ConflictsWithBase {
		t.Fatalf("the missing peer fact did not make the overlay unread: head %+v, pull %+v", head, subjectVerdict)
	}
	if got := writesAt(w.since(), subject); len(got) != 0 {
		t.Fatalf("an unread peer changed the check as soon as its link read was owed: %+v", got)
	}

	const bound = 15 * time.Minute
	h.Clock.Set(start.Add(bound - time.Second))
	if n := h.Exec(`update merge_window_repositories set read_at = $2 where repo = $1`,
		mergewindowtest.Repo, h.Clock.Now()).RowsAffected(); n != 1 {
		t.Fatalf("updated %d repository observation times, want one", n)
	}
	if due := h.Pass(); due.IsZero() || due.After(start.Add(bound)) {
		t.Fatalf("the last pass before the bound returned %s, want to wake by %s", due, start.Add(bound))
	}
	if got := writesAt(w.since(), subject); len(got) != 0 {
		t.Fatalf("the base-conflict check changed before the peer fact reached the bound: %+v", got)
	}
	h.Clock.Advance(time.Second)
	h.Pass()
	got := writesAt(w.since(), subject)
	if len(got) != 1 || got[0].Method != http.MethodPost || got[0].Conclusion != "action_required" || got[0].ID <= old.ID {
		t.Fatalf("at the bound, expected one newer action_required on the subject %s: %+v", subject, got)
	}
	if got[0].Title != old.Title {
		t.Fatalf("the unread check lost the known base conflict: old title %q, new title %q", old.Title, got[0].Title)
	}
}

func TestRepositoryReadGapPublishesActionRequiredUntilRecovery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		neverRead bool
	}{
		{name: "stale"},
		{name: "never_read", neverRead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := factWaitRig(t)
			r.issue("ACME-1", "ACME", 1, "0010")
			head := r.open(1, "ACME-1", true, "s.txt")
			now := time.Now().UTC().Truncate(time.Microsecond)
			staleAt := now.Add(-15*time.Minute - time.Second)
			if tc.neverRead {
				r.h.Exec(`delete from merge_window_repositories where repo = $1`, mergewindowtest.Repo)
				r.h.Clock.Set(staleAt)
				r.h.Pass()
			} else {
				r.h.Reconcile()
				r.h.Exec(`update merge_window_repositories set read_at = $2 where repo = $1`, mergewindowtest.Repo, staleAt)
			}
			r.h.Clock.Set(now)
			r.h.Pass()
			unread := requireUnreadPublication(t, r.h, head, "GitHub not read since "+staleAt.Format(time.RFC3339))

			r.h.Reconcile()
			var readAt time.Time
			if err := r.h.Store.Pool.QueryRow(t.Context(), `select read_at from merge_window_repositories where repo = $1`, mergewindowtest.Repo).Scan(&readAt); err != nil {
				t.Fatal(err)
			}
			if !readAt.After(staleAt) {
				t.Fatalf("recovery recorded read_at %s, want a read after %s", readAt, staleAt)
			}
			r.h.Clock.Set(time.Now().UTC().Truncate(time.Microsecond))
			if tc.neverRead {
				// The first read turns the check public, so it owes every open pull request a
				// read, due at the read's end, which the refresh the read wakes answers: it reads
				// #1 from GitHub, where its issue's external link credits it again.
				r.h.GitHub.ServePullReads()
				r.h.Refresh()
			}
			r.h.Pass()
			cleared := r.requireRun(t, "after a complete read", head, "success", freeTitle(1))
			if cleared.Head != unread.Head || cleared.Status != "completed" || cleared.ID <= unread.ID {
				t.Fatalf("recovery posted %+v, want a new completed run at %s after %d", cleared, unread.Head, unread.ID)
			}
		})
	}
}

// A head that gave way while GitHub was not read, and after the next complete read waits for one
// missing fact, shows that wait in place of its give-way run: the give-way no longer says why the
// window does not judge the head. The wait's run is a check write like any other, so the
// check-write budget holds it back until a slot frees. On 2027-01-02 theorem-labs/agent-infra kept
// "Could not judge: GitHub not read since 2026-12-07T23:36:13Z" on 220 waiting heads for up to 13
// minutes after a complete read.
// The rules require the window's check, where a give-way concludes action_required. The budget
// here holds half a minute's attempts, as many as a patch may use and fewer than a new run may.
// A second head, opened after the gap, has no run and lacks the same fact: it waits, so neither
// pass creates a run for it.
//
// Fails where a head that waits for facts keeps whatever run is posted: the give-way stays after
// the budget frees; where the patch takes the whole minute's allowance: it is written while the
// budget holds half of it; and where the heads do not wait: the second head gets a run.
func TestAWaitingHeadReplacesItsGiveWayRunWithinTheCheckWriteBudget(t *testing.T) {
	t.Parallel()
	r := factWaitRig(t)
	r.h.RequireChecks("ci-ok", checknames.MergeWindowCheck)
	w := &writes{h: r.h}
	r.issue("ACME-1", "ACME", 1, "0010")
	head := r.open(1, "ACME-1", true, "s.txt")
	now := time.Now().UTC().Truncate(time.Microsecond)
	lastRead := now.Add(-mergewindow.GitHubReadBound - time.Second)
	r.h.Reconcile()
	r.h.Exec(`update merge_window_repositories set read_at = $2 where repo = $1`, mergewindowtest.Repo, lastRead)
	r.h.Clock.Set(now)
	r.h.Pass()
	stamp := lastRead.Format(time.RFC3339)
	gaveWay := r.requireRun(t, "the read gap", head, "action_required", "Could not judge: GitHub not read since "+stamp)
	w.since()
	r.issue("ACME-2", "ACME", 1, "0020")
	waiter := r.open(2, "ACME-2", true, "t.txt")
	r.h.Reconcile()

	var spent int
	if err := r.h.Store.Pool.QueryRow(t.Context(), `select count(*) from merge_window_post_attempts
		where installation = 'installation:1' and attempted_at > $1`, now.Add(-time.Minute)).Scan(&spent); err != nil {
		t.Fatal(err)
	}
	if spent >= mergewindow.CapWaitPostsPerMinute {
		t.Fatalf("the read gap spent %d attempts of the minute, want fewer than %d", spent, mergewindow.CapWaitPostsPerMinute)
	}
	r.h.Exec(`insert into merge_window_post_attempts (installation, attempted_at)
		select 'installation:1', $1 from generate_series(1, $2)`, now, mergewindow.CapWaitPostsPerMinute-spent)
	r.h.Evaluator.Bot = botWithNoFacts{r.h.Evaluator.Bot}
	r.h.Exec(`update merge_window_repositories set read_at = $1`, now)
	r.h.Pass()
	r.requireNotJudged(t, "after a complete read", 1, "the merge bot's groups")
	r.requireNotJudged(t, "after a complete read", 2, "the merge bot's groups")
	requireYoungFact(t, r.h, "the merge bot's groups", now)
	w.require(t, "after a complete read, with half the minute's budget spent")
	if kept := r.requireRun(t, "with half the minute's budget spent", head, "action_required", gaveWay.Title); kept.ID != gaveWay.ID {
		t.Fatalf("with half the budget spent the head's run changed from %+v to %+v", gaveWay, kept)
	}

	r.h.Clock.Set(now.Add(time.Minute + time.Microsecond))
	r.h.Exec(`update merge_window_repositories set read_at = $1`, r.h.Clock.Now())
	r.h.Pass()
	r.requireNotJudged(t, "once the budget frees", 1, "the merge bot's groups")
	requireYoungFact(t, r.h, "the merge bot's groups", now)
	w.require(t, "once the budget frees", patch(head))
	shown := r.requireRun(t, "once the budget frees", head, "action_required", "Not judged: #1 waits for the merge bot's groups")
	if shown.ID != gaveWay.ID {
		t.Errorf("the wait's run is %d, want the give-way run %d with a new title: both are action_required", shown.ID, gaveWay.ID)
	}
	if strings.Contains(shown.Title+" "+shown.Summary, stamp) || !strings.Contains(shown.Summary, "the merge bot's groups") {
		t.Errorf("the wait's run reads %q: %q, want the wait's summary in place of the give-way's", shown.Title, shown.Summary)
	}
	if run, ok := r.h.GitHub.LatestCheckRun(waiter); ok {
		t.Errorf("the second head, which waits, has run %d %s %q, want none", run.ID, run.Conclusion, run.Title)
	}
}

// A journal that lost the answer to a title patch learns the title GitHub shows where either title
// is a give-way. A head that waits for a young fact then replaces the give-way GitHub shows, and
// keeps the wait GitHub shows.
//
// Fails where the journal copies only a legacy give-way's title: the give-way stays after a
// complete read (github_shows_the_give_way), or the wait is written over (github_shows_the_wait).
func TestAWaitReadsTheTitleGitHubShowsAfterALostTitleResponse(t *testing.T) {
	t.Parallel()
	const waitTitle, waitSummary = "Not judged: #1 waits for the merge bot's groups", "#1 waits for the merge bot's groups"
	for _, tc := range []struct {
		name            string
		giveWayOnGitHub bool
	}{
		{name: "github_shows_the_give_way", giveWayOnGitHub: true},
		{name: "github_shows_the_wait"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := factWaitRig(t)
			r.h.RequireChecks("ci-ok", checknames.MergeWindowCheck)
			w := &writes{h: r.h}
			r.issue("ACME-1", "ACME", 1, "0010")
			head := r.open(1, "ACME-1", true, "s.txt")
			now := time.Now().UTC().Truncate(time.Microsecond)
			lastRead := now.Add(-mergewindow.GitHubReadBound - time.Second)
			r.h.Reconcile()
			r.h.Exec(`update merge_window_repositories set read_at = $2 where repo = $1`, mergewindowtest.Repo, lastRead)
			r.h.Clock.Set(now)
			r.h.Pass()
			gaveWay := r.requireRun(t, "the read gap", head, "action_required", "Could not judge: GitHub not read since "+lastRead.Format(time.RFC3339))
			if tc.giveWayOnGitHub {
				r.h.Exec(`update merge_window_verdicts set title = $3 where repo = $1 and head_sha = $2`, mergewindowtest.Repo, head, waitTitle)
			} else {
				late := gaveWay
				late.Method, late.Title, late.Summary = http.MethodPatch, waitTitle, waitSummary
				r.h.GitHub.LandLatePatch(late)
				r.requireRun(t, "the late title patch", head, "action_required", waitTitle)
			}
			r.h.Exec(`insert into merge_window_post_attempts (installation, attempted_at, repo, head_sha, unresolved)
				values ('installation:1', $1, $2, $3, true)`, now, mergewindowtest.Repo, head)
			w.since()

			r.h.Evaluator.Bot = botWithNoFacts{r.h.Evaluator.Bot}
			r.h.Exec(`update merge_window_repositories set read_at = $1`, now)
			reads := r.h.GitHub.PublicationReads()
			r.h.Pass()
			if r.h.GitHub.PublicationReads() <= reads {
				t.Fatal("the pass did not observe the unresolved title patch")
			}
			r.requireNotJudged(t, "after a complete read", 1, "the merge bot's groups")
			requireYoungFact(t, r.h, "the merge bot's groups", now)
			if tc.giveWayOnGitHub {
				w.require(t, "after a complete read, GitHub showing the give-way", patch(head))
			} else {
				w.require(t, "after a complete read, GitHub showing the wait")
			}
			shown := r.requireRun(t, "after a complete read", head, "action_required", waitTitle)
			if shown.ID != gaveWay.ID {
				t.Errorf("the head's run is %d, want run %d with the wait's title", shown.ID, gaveWay.ID)
			}
			if !tc.giveWayOnGitHub && shown.Summary != waitSummary {
				t.Errorf("the wait GitHub shows reads %q, want its own summary %q kept", shown.Summary, waitSummary)
			}
		})
	}
}

// requireYoungFact fails unless the pass row holds a missing fact that starts with fact, missing
// since at, so the heads that lack only it wait for it.
func requireYoungFact(t *testing.T, h *mergewindowtest.Harness, fact string, at time.Time) {
	t.Helper()
	var raw []byte
	if err := h.Store.Pool.QueryRow(t.Context(), `select missing_facts from merge_window_passes where repo = $1`, mergewindowtest.Repo).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var stored struct {
		Since map[string]time.Time `json:"since"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	for name, since := range stored.Since {
		if strings.HasPrefix(name, fact) {
			if !since.Equal(at) {
				t.Fatalf("%q is missing since %s, want %s, within the fact wait", name, since, at)
			}
			return
		}
	}
	t.Fatalf("the pass row's missing facts %v name no %q", stored.Since, fact)
}

// A repository read GitHub refuses leaves read_at where it was, so once GitHubReadBound passes the
// window replaces the held and free settlements of both pull requests with action_required runs
// that name the last read, and the next complete read publishes new judgments after them, which
// the check-run list with filter=all shows in order.
// Fails where a refused read moves read_at, where the gap keeps the earlier settlements, or where
// recovery edits the action_required runs in place of posting new ones.
func TestARefusedRepositoryReadReplacesSettlementsUntilACompleteRead(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newPair(t)
	h := x.h
	h.Evaluator.FactWait = -1
	h.Approve(2, x.q)
	h.Reconcile()

	readAt := func() time.Time {
		t.Helper()
		var at time.Time
		if err := h.Store.Pool.QueryRow(t.Context(), `select read_at from merge_window_repositories where repo = $1`,
			mergewindowtest.Repo).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	lastRead := readAt()
	h.Clock.Set(lastRead.Add(time.Second))
	h.Pass()
	held := requireLatestPublication(t, h, x.p, "failure", "Held by #2")
	cleared := requireLatestPublication(t, h, x.q, "success", freeTitle(2))

	h.GitHub.FailQueueReads(1)
	if err := h.TryReconcile(); err == nil {
		t.Fatal("reconcile accepted a refused repository read")
	}
	if after := readAt(); !after.Equal(lastRead) {
		t.Fatalf("the refused read moved read_at from %s to %s", lastRead, after)
	}
	h.Clock.Set(lastRead.Add(16 * time.Minute))
	h.Pass()
	missing := "GitHub not read since " + lastRead.UTC().Format(time.RFC3339)
	gapPeer := requireUnreadPublication(t, h, x.p, missing)
	gapOwner := requireUnreadPublication(t, h, x.q, missing)
	if gapPeer.ID <= held.ID || gapOwner.ID <= cleared.ID {
		t.Fatalf("the read gap did not replace both earlier settlements: #%d -> #%d, #%d -> #%d",
			held.ID, gapPeer.ID, cleared.ID, gapOwner.ID)
	}

	h.Reconcile()
	h.Clock.Set(readAt().Add(time.Second))
	h.Pass()
	peer := requireLatestPublication(t, h, x.p, "failure", "Held by #2")
	owner := requireLatestPublication(t, h, x.q, "success", freeTitle(2))
	if peer.ID <= gapPeer.ID || owner.ID <= gapOwner.ID {
		t.Fatalf("the complete read did not publish new judgments: #%d -> #%d, #%d -> #%d",
			gapPeer.ID, peer.ID, gapOwner.ID, owner.ID)
	}
	requireSettlementHistory(t, h, x.p, gapPeer.ID, peer.ID, "failure")
	requireSettlementHistory(t, h, x.q, gapOwner.ID, owner.ID, "success")
}

func requireUnreadPublication(t *testing.T, h *mergewindowtest.Harness, head, fact string) mergewindowtest.PostedCheckRun {
	t.Helper()
	run, ok := h.GitHub.LatestCheckRun(head)
	if !ok || run.Status != "completed" || run.Conclusion != "action_required" ||
		!strings.Contains(run.Title+" "+run.Summary, fact) ||
		!strings.Contains(run.Summary, "check_name=merge-window") || !strings.Contains(run.Summary, "filter=all") {
		t.Fatalf("GitHub's run at %s = %+v (present %t), want completed action_required naming %q and the check-list parameters",
			head, run, ok, fact)
	}
	return run
}

func requireReadGapWrites(t *testing.T, w *writes, step, method string, since time.Time, heads ...string) {
	t.Helper()
	got := w.since()
	if len(got) != len(heads) {
		t.Fatalf("%s: wrote %+v, want one %s at each of %v", step, got, method, heads)
	}
	for _, head := range heads {
		k := slices.IndexFunc(got, func(p mergewindowtest.PostedCheckRun) bool { return p.Head == head && p.Method == method })
		if k < 0 {
			t.Fatalf("%s: wrote %+v, want %s at %s", step, got, method, head)
		}
		stamp := since.UTC().Format(time.RFC3339)
		run := requireUnreadPublication(t, w.h, head, "GitHub not read since "+stamp)
		if !strings.Contains(run.Title, stamp) {
			t.Fatalf("%s: run %d title %q does not identify the last read's time %s", step, run.ID, run.Title, stamp)
		}
		if run.ID != got[k].ID {
			t.Fatalf("%s: the %s wrote run %d, want the current run %d", step, method, got[k].ID, run.ID)
		}
	}
}

func requireSettlementHistory(t *testing.T, h *mergewindowtest.Harness, head string, unread, recovered int64, conclusion string) {
	t.Helper()
	client := h.GitHubClient()
	token, err := client.RepositoryToken(t.Context(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	path := "/repos/" + mergewindowtest.Repo + "/commits/" + head + "/check-runs?check_name=merge-window&filter=all&per_page=100"
	body, status, _, err := client.Read(t.Context(), token, path)
	if err != nil || status != http.StatusOK {
		t.Fatalf("list all settlements at %s: HTTP %d, %v", head, status, err)
	}
	var response struct {
		Runs []struct {
			ID         int64
			Head       string `json:"head_sha"`
			Conclusion string
		} `json:"check_runs"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatal(err)
	}
	got := map[int64]string{}
	for _, run := range response.Runs {
		if run.Head != head {
			t.Fatalf("listing at %s included a run at %s", head, run.Head)
		}
		got[run.ID] = run.Conclusion
	}
	if got[unread] != "action_required" || got[recovered] != conclusion || unread >= recovered {
		t.Fatalf("settlements at %s = %v, want run %d action_required followed by %d %s", head, got, unread, recovered, conclusion)
	}
}

// At a head with a posted run the bound counts for each fact, not for each head. On a busy
// repository a different peer has just been pushed at each pass, so a head can lack one fact or
// another for as long as pushes come, while no fact is missing for long.
//
// Fails where the bound counts from the head's first missing fact: the third push posts Not judged.
func TestTheBoundCountsForEachFactAlone(t *testing.T) {
	t.Parallel()
	r := factWaitRig(t)
	r.issue("ACME-1", "ACME", 3, "0050")
	subject := r.open(1, "ACME-1", true, "s.txt")
	opened := map[int]string{}
	for n := 2; n <= 5; n++ {
		key := fmt.Sprintf("ACME-%d", n)
		r.issue(key, "ACME", 1, fmt.Sprintf("001%d", n))
		opened[n] = r.open(n, key, true, fmt.Sprintf("other%d.txt", n))
	}
	r.pass(true)
	before := r.requireRun(t, "the first pass", subject, "success", freeTitle(1))

	for n := 2; n <= 5; n++ {
		if n > 2 {
			apart := r.h.Commit(opened[n-1], "leaves the subject's file again", map[string]string{fmt.Sprintf("other%d.txt", n-1): "again\n"})
			r.h.Push(n-1, apart)
			r.h.Settle(n-1, apart)
			r.h.Approve(n-1, apart)
		}
		r.h.PushUnread(n, r.h.Commit(opened[n], "edits the subject's file", map[string]string{"s.txt": "peer\n"}))
		r.h.Pass()
		r.requireNotJudged(t, fmt.Sprintf("the push of #%d", n), 1, fmt.Sprintf("the GitHub facts of #%d", n))
		r.later(10 * time.Minute)
		if after := r.requireRun(t, fmt.Sprintf("ten minutes after the push of #%d", n), subject, "success", freeTitle(1)); after.ID != before.ID {
			t.Fatalf("the push of #%d changed the check run from %+v to %+v", n, before, after)
		}
	}
	r.later(mergewindow.GitHubReadBound - 10*time.Minute)
	r.requireRun(t, "one fact missing for the bound", subject, "action_required", "Not judged: #1 waits for whether #5 holds it; the GitHub facts of #5")
}

// A head with no check run waits for missing facts at most the bound in a row, whichever facts
// they are: a new pull request on a busy repository lacks one peer's facts after another, and
// without a run of its own it has no check at all, so the bound counts from the first pass that
// found it waiting. A head with a posted run keeps the rule of TestTheBoundCountsForEachFactAlone.
// This morning (2027-01-02) agent-infra heads waited 83 to 124 minutes with no run this way.
//
// Fails where the bound counts for each fact alone at a head with no run: fifteen minutes after
// the subject first waits, its latest fact is five minutes old and it still has no run.
func TestAHeadWithNoRunWaitsAtMostTheBoundForFactsInARow(t *testing.T) {
	t.Parallel()
	r := factWaitRig(t)
	opened := map[int]string{}
	for n := 2; n <= 3; n++ {
		key := fmt.Sprintf("ACME-%d", n)
		r.issue(key, "ACME", 1, fmt.Sprintf("001%d", n))
		opened[n] = r.open(n, key, true, fmt.Sprintf("other%d.txt", n))
	}
	r.pass(true)
	r.requireRun(t, "the peers' first pass", opened[2], "success", freeTitle(2))

	r.issue("ACME-1", "ACME", 3, "0050")
	subject := r.open(1, "ACME-1", true, "s.txt")
	r.h.Reconcile()
	r.h.PushUnread(2, r.h.Commit(opened[2], "edits the subject's file", map[string]string{"s.txt": "peer\n"}))
	start := r.h.Clock.Now()
	r.h.Pass()
	r.requireNotJudged(t, "the subject's first pass", 1, "the GitHub facts of #2")
	r.requireNoRun(t, "the subject's first pass", subject)
	r.later(10 * time.Minute)
	r.requireNoRun(t, "ten minutes after the subject first waits", subject)

	apart := r.h.Commit(opened[2], "leaves the subject's file again", map[string]string{"other2.txt": "again\n"})
	r.h.Push(2, apart)
	r.h.Settle(2, apart)
	r.h.Approve(2, apart)
	r.h.PushUnread(3, r.h.Commit(opened[3], "edits the subject's file", map[string]string{"s.txt": "peer\n"}))
	due := r.h.Pass()
	r.requireNotJudged(t, "the push of #3", 1, "the GitHub facts of #3")
	r.requireNoRun(t, "the push of #3, ten minutes after the subject first waits", subject)
	if bound := start.Add(mergewindow.GitHubReadBound); due.IsZero() || due.After(bound) {
		t.Errorf("the pass after the push of #3 asks to run again at %s, want no later than %s, when the subject has waited the bound", due, bound)
	}
	r.later(start.Add(mergewindow.GitHubReadBound).Sub(r.h.Clock.Now()))
	r.requireRun(t, "the bound after the subject first waits", subject, "action_required", "Not judged: #1 waits for whether #3 holds it; the GitHub facts of #3")
}

// A queued pull request whose queue place the window cannot read again keeps the run published at
// its head (TestAQueuedRequestKeepsItsPublishedSuccessWhileTheQueueIsUnread). Where none is
// published there, its head waits as any head with no run: the first pass posts the merge group's
// run and nothing at P's head, and asks to run again by the bound; 14 minutes later P's head still
// has no run; at the bound it gets a Not judged run. A pass or a hold judged without P's queue place
// says that P waits for that place, since the place decides it; a verdict already Not judged, as
// where P's review is required, names its own fact.
//
// Fails where a queue stay with no published run gets none for as long as the queue is unread: P's
// head has no run at the bound. The pass 14 minutes in is the control that fails where the stay
// posts before the bound.
func TestAQueuedHeadWithNoRunGetsANotJudgedRunAtTheBound(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	for _, row := range []struct {
		name, pFile string
		approveQ    bool
		dismissP    bool
		title       string
	}{
		{name: "free outside the queue", pFile: "p.txt", approveQ: true, title: "Not judged: #1 waits for its place in the merge queue"},
		{name: "held outside the queue", pFile: "s.txt", approveQ: true, title: "Not judged: #1 waits for its place in the merge queue"},
		{name: "its review required", pFile: "p.txt", dismissP: true, title: "Not judged: #1 waits for its queue"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			x := newPairWith(t, row.pFile, true)
			h := x.h
			h.Clock = clocktest.New(h.Clock.Now().UTC().Truncate(time.Microsecond))
			h.Evaluator.Clock = h.Clock
			group := h.Enqueue(1)
			if row.dismissP {
				h.Dismiss(1)
			}
			if row.approveQ {
				h.Approve(2, x.q)
			}
			(&stay{pair: x}).failQueueRead(t)
			start := h.Clock.Now()
			later := func(step string, d time.Duration) (time.Time, mergewindowtest.PostedCheckRun, bool) {
				t.Helper()
				h.Clock.Advance(d)
				h.Exec(`update merge_window_repositories set read_at = $1`, h.Clock.Now())
				due := h.Pass()
				run, ok := h.GitHub.LatestCheckRun(x.p)
				if ok && h.Clock.Now().Before(start.Add(mergewindow.GitHubReadBound)) {
					t.Fatalf("%s: P's head has the run %+v, want none before the bound", step, run)
				}
				return due, run, ok
			}
			due, _, _ := later("the first pass", 0)
			if run, ok := h.GitHub.LatestCheckRun(group); !ok || run.Conclusion != "success" || run.Title != mergeGroupTitle {
				t.Fatalf("the first pass gave the merge group %+v (posted %t), want its success", run, ok)
			}
			if bound := start.Add(mergewindow.GitHubReadBound); due.IsZero() || due.After(bound) {
				t.Errorf("the first pass asks to run again at %s, want no later than %s, when P's head has waited the bound", due, bound)
			}
			later("14 minutes in", 14*time.Minute)
			_, run, ok := later("at the bound", time.Minute)
			if !ok || run.Conclusion != "action_required" || run.Title != row.title {
				t.Fatalf("at the bound P's head has the run %+v (posted %t), want action_required titled %q", run, ok, row.title)
			}
		})
	}
}

func missingFactRig(t *testing.T) (*verdictRig, *heldLabels) {
	t.Helper()
	r := factWaitRig(t)
	labels := &heldLabels{h: r.h}
	r.h.Evaluator.CIGate, r.h.Evaluator.Labels = []string{mergewindowtest.Repo}, labels
	return r, labels
}

// TestMergeWindowMissingFact: Dispatch lacks a fact that a decision needs, here the GitHub facts of
// a new head of another pull request. A push delivers that head; then each case moves the clock and
// delivers no event.
//
//   - kept_until_15_minutes: #1 holds #2, and #1 is pushed with its GitHub facts unread. Until the fact
//     has been missing for GitHubReadBound (15 minutes), the fake GitHub takes no write to #2's
//     check run, and its merge-window:held label gets no write. A pass that another wake
//     runs comes 67 seconds after the push, off the evaluator's own five-minute steps. Then each
//     pass runs at the moment the pass before it asks for, as the evaluator's loop runs them, and
//     the first pass at or after the bound runs at the bound: there the check says "Not judged"
//     and names the fact, and the label goes. Fails where the check or the label changes before
//     the bound, or where no pass is asked for at the bound.
//   - times_do_not_add: the GitHub facts of #2 are missing for ten minutes, then read, and those
//     of #3 are missing for ten minutes more. The check of #1 stays. It says "Not judged" once the
//     GitHub facts of #3 alone have been missing for the bound. Fails where the wait adds the times
//     of the two facts.
//   - only_where_needed: #3 conflicts with neither #1 nor #2, so it does not need #1's facts.
//     #2's posted "Held by #1" stays until the bound and then changes, and #3's check run and
//     label stay as they are. Fails where a pull request that does not need the fact changes.
//   - bot_takes_nothing_on_kept_check: #1's passing check stays while whether #2 holds it is not
//     read, and the group the merge bot builds from the pass (mergebot.Build) does not hold #1.
//     The control is the pass before #2's push, whose group holds #1.
//   - owed_read_moves_label_with_check: #1 holds #2, and a read of #1 is owed from a moment with no
//     event after it. A second before the owed read reaches the bound, #2's check run and label
//     stay. Once it passes the bound, the fact has been missing for the bound already, so the
//     check says "Not judged" and names it, and the label goes in the same pass. Fails where the
//     label waits a bound of its own from that pass while the check has given way.
func TestMergeWindowMissingFact(t *testing.T) {
	t.Parallel()
	const bound = mergewindow.GitHubReadBound
	held := "Not judged: #2 waits for whether #1 holds it; the GitHub facts of #1 at its current head and base"
	type postedRun struct {
		run    mergewindowtest.PostedCheckRun
		writes int
	}
	writes := func(r *verdictRig, head string) int {
		n := 0
		for _, p := range r.h.GitHub.Posted() {
			if p.Head == head {
				n++
			}
		}
		return n
	}
	posted := func(t *testing.T, r *verdictRig, step, head, conclusion, title string) postedRun {
		t.Helper()
		return postedRun{r.requireRun(t, step, head, conclusion, title), writes(r, head)}
	}
	keeps := func(t *testing.T, r *verdictRig, step, head string, before postedRun) {
		t.Helper()
		after := r.requireRun(t, step, head, before.run.Conclusion, before.run.Title)
		if after != before.run || writes(r, head) != before.writes {
			t.Fatalf("%s: the check run is %+v after %d writes to the head, want %+v after %d", step, after, writes(r, head), before.run, before.writes)
		}
	}

	t.Run("kept_until_15_minutes", func(t *testing.T) {
		t.Parallel()
		r, labels := missingFactRig(t)
		r.issue("ACME-1", "ACME", 1, "A")
		r.issue("ACME-2", "ACME", 2, "M")
		holder := r.open(1, "ACME-1", true, "s.txt")
		lower := r.open(2, "ACME-2", true, "s.txt")
		r.pass(true)
		r.requireHeld(t, "the first pass", 2, 1)
		requireWrites(t, "the first pass", labels, "add "+mergewindowtest.Repo+" #2")
		before := posted(t, r, "the first pass", lower, "failure", "Held by #1")
		r.h.PushUnread(1, r.h.Commit(holder, "#1 edits s.txt again", map[string]string{"s.txt": "#1 again\n"}))
		start := r.h.Clock.Now()
		r.h.Pass()
		r.requireNotJudged(t, "the push of #1", 2, "the GitHub facts of #1 at its current head and base")
		keeps(t, r, "the push of #1", lower, before)
		requireWrites(t, "the push of #1", labels)
		due := r.later(67 * time.Second)
		keeps(t, r, "a pass that another wake runs", lower, before)
		requireWrites(t, "a pass that another wake runs", labels)
		for passes := 1; ; passes++ {
			now := r.h.Clock.Now()
			if passes > 100 || !due.After(now) || due.After(start.Add(bound)) && now.Before(start.Add(bound)) {
				t.Fatalf("pass %d at %s asks for the next pass at %s; want a later moment, and none past %s, when the fact reaches the bound",
					passes, now, due, start.Add(bound))
			}
			due = r.later(due.Sub(now))
			step := fmt.Sprintf("the pass asked for at %s", r.h.Clock.Now().Sub(start))
			if r.h.Clock.Now().Before(start.Add(bound)) {
				keeps(t, r, step, lower, before)
				requireWrites(t, step, labels)
				continue
			}
			r.requireRun(t, step, lower, "action_required", held)
			requireWrites(t, step, labels, "remove "+mergewindowtest.Repo+" #2")
			break
		}
	})

	t.Run("times_do_not_add", func(t *testing.T) {
		t.Parallel()
		r := factWaitRig(t)
		r.issue("ACME-1", "ACME", 3, "0050")
		subject := r.open(1, "ACME-1", true, "s.txt")
		opened := map[int]string{}
		for n := 2; n <= 3; n++ {
			key := fmt.Sprintf("ACME-%d", n)
			r.issue(key, "ACME", 1, fmt.Sprintf("001%d", n))
			opened[n] = r.open(n, key, true, fmt.Sprintf("other%d.txt", n))
		}
		r.pass(true)
		before := posted(t, r, "the first pass", subject, "success", freeTitle(1))
		r.h.PushUnread(2, r.h.Commit(opened[2], "edits the subject's file", map[string]string{"s.txt": "peer\n"}))
		r.h.Pass()
		r.requireNotJudged(t, "the push of #2", 1, "the GitHub facts of #2 at its current head and base")
		r.later(10 * time.Minute)
		keeps(t, r, "the GitHub facts of #2 missing for ten minutes", subject, before)
		apart := r.h.Commit(opened[2], "leaves the subject's file again", map[string]string{"other2.txt": "again\n"})
		r.h.Push(2, apart)
		r.h.Settle(2, apart)
		r.h.Approve(2, apart)
		r.h.PushUnread(3, r.h.Commit(opened[3], "edits the subject's file", map[string]string{"s.txt": "peer\n"}))
		r.h.Pass()
		r.requireNotJudged(t, "the push of #3", 1, "the GitHub facts of #3 at its current head and base")
		r.later(10 * time.Minute)
		keeps(t, r, "twenty minutes of missing facts, ten of each", subject, before)
		r.later(bound - 10*time.Minute)
		r.requireRun(t, "the GitHub facts of #3 missing for the bound", subject, "action_required",
			"Not judged: #1 waits for whether #3 holds it; the GitHub facts of #3 at its current head and base")
	})

	t.Run("only_where_needed", func(t *testing.T) {
		t.Parallel()
		r, labels := missingFactRig(t)
		r.issue("ACME-1", "ACME", 1, "A")
		r.issue("ACME-2", "ACME", 2, "M")
		r.issue("ACME-3", "ACME", 3, "T")
		holder := r.open(1, "ACME-1", true, "s.txt")
		lower := r.open(2, "ACME-2", true, "s.txt")
		other := r.open(3, "ACME-3", true, "t.txt")
		r.pass(true)
		r.requireHeld(t, "the first pass", 2, 1)
		r.requireFree(t, "the first pass", 3)
		requireWrites(t, "the first pass", labels, "add "+mergewindowtest.Repo+" #2")
		heldBefore := posted(t, r, "the first pass", lower, "failure", "Held by #1")
		before := posted(t, r, "the first pass", other, "success", freeTitle(3))
		r.h.PushUnread(1, r.h.Commit(holder, "#1 edits s.txt again", map[string]string{"s.txt": "#1 again\n"}))
		r.h.Pass()
		r.requireNotJudged(t, "the push of #1", 2, "the GitHub facts of #1 at its current head and base")
		keeps(t, r, "the push of #1", lower, heldBefore)
		keeps(t, r, "the push of #1", other, before)
		r.later(bound)
		r.requireRun(t, "at the bound", lower, "action_required", held)
		r.requireFree(t, "at the bound", 3)
		keeps(t, r, "at the bound", other, before)
		requireWrites(t, "at the bound", labels, "remove "+mergewindowtest.Repo+" #2")
	})

	t.Run("bot_takes_nothing_on_kept_check", func(t *testing.T) {
		t.Parallel()
		r := factWaitRig(t)
		r.issue("ACME-1", "ACME", 2, "M")
		r.issue("ACME-2", "ACME", 1, "A")
		subject := r.open(1, "ACME-1", true, "s.txt")
		peer := r.open(2, "ACME-2", true, "t.txt")
		r.pass(true)
		before := posted(t, r, "the first pass", subject, "success", freeTitle(1))
		// Each pull request belongs to an issue, so the merge bot takes it only with its issue's
		// acceptance required and passed (mergebot.issueReadinessWithWait).
		accepted := mergebot.IssueResults{Read: true, AcceptanceRequired: true, AcceptancePassed: true}
		takes := func(step string) bool {
			t.Helper()
			e, s := r.last(t)
			if !slices.ContainsFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 1 }) {
				t.Fatalf("%s: the pass's snapshot holds no #1", step)
			}
			g := mergebot.Build(mergebot.Input{Repo: s.Repo, Now: r.h.Clock.Now(), Mode: mergebot.ModePrint, Snapshot: s, Evaluation: e,
				Results: map[int]mergebot.IssueResults{1: accepted, 2: accepted}, Size: 4})
			return slices.ContainsFunc(g.Members, func(m mergebot.Member) bool { return m.Number == 1 })
		}
		if !takes("the first pass") {
			t.Fatal("the control: the merge bot's group does not hold #1 at its passing check before any fact is missing")
		}
		r.h.PushUnread(2, r.h.Commit(peer, "#2 edits s.txt", map[string]string{"s.txt": "#2\n"}))
		r.h.Pass()
		r.requireNotJudged(t, "the push of #2", 1, "the GitHub facts of #2 at its current head and base")
		for _, step := range []string{"the push of #2", "a second before the bound"} {
			if step == "a second before the bound" {
				r.later(bound - time.Second)
			}
			keeps(t, r, step, subject, before)
			if takes(step) {
				t.Fatalf("%s: the merge bot's group holds #1 on its kept check, though whether #2 holds it is not read", step)
			}
		}
	})

	t.Run("owed_read_moves_label_with_check", func(t *testing.T) {
		t.Parallel()
		r, labels := missingFactRig(t)
		r.issue("ACME-1", "ACME", 1, "A")
		r.issue("ACME-2", "ACME", 2, "M")
		r.open(1, "ACME-1", true, "s.txt")
		lower := r.open(2, "ACME-2", true, "s.txt")
		r.pass(true)
		r.requireHeld(t, "the first pass", 2, 1)
		requireWrites(t, "the first pass", labels, "add "+mergewindowtest.Repo+" #2")
		before := posted(t, r, "the first pass", lower, "failure", "Held by #1")
		owed := r.h.Clock.Now()
		r.h.Exec(`insert into merge_window_repairs (repo, number, reason, owed_at, read_owed) values ($1, 1, 'marker', $2, true)`,
			mergewindowtest.Repo, owed)
		r.later(bound - time.Second)
		keeps(t, r, "a read of #1 owed for a second less than the bound", lower, before)
		requireWrites(t, "a read of #1 owed for a second less than the bound", labels)
		r.later(2 * time.Second)
		fact := "the GitHub facts of #1, not read since " + owed.UTC().Format(time.RFC3339)
		r.requireRun(t, "a read of #1 owed past the bound", lower, "action_required", "Not judged: #2 waits for whether #1 holds it; "+fact)
		requireWrites(t, "a read of #1 owed past the bound", labels, "remove "+mergewindowtest.Repo+" #2")
	})
}

// The time a fact has been missing from is the repository's, not a process's: replicas take the
// passes in turn, and a worker restarts at each deploy.
//
// Fails where each process keeps its own times: the second replica posts nothing at the bound, and
// the first one posts Not judged for a fact that was missing for a moment, long after it last was.
func TestTheBoundCountsAcrossReplicas(t *testing.T) {
	t.Parallel()
	const bound = 15 * time.Minute
	twoReplicas := func(t *testing.T) (r *verdictRig, first, second *mergewindow.Evaluator, head string) {
		r = factWaitRig(t)
		r.issue("ACME-1", "ACME", 1, "0010")
		head = r.open(1, "ACME-1", true, "s.txt")
		r.pass(true)
		r.requireRun(t, "the first pass", head, "success", freeTitle(1))
		first = r.h.Evaluator
		second = replica(first)
		second.Bot, second.ClaimRepos, second.OnEvaluation = first.Bot, first.ClaimRepos, first.OnEvaluation
		first.Bot = botWithNoFacts{first.Bot}
		return r, first, second, head
	}

	t.Run("a fact one replica found missing reaches the bound in the other's pass", func(t *testing.T) {
		t.Parallel()
		r, first, second, head := twoReplicas(t)
		second.Bot = first.Bot
		r.later(time.Second)
		r.requireNotJudged(t, "the first replica's pass", 1, "the merge bot's groups")
		r.h.Evaluator = second
		r.later(bound - time.Second)
		r.requireRun(t, "the second replica's pass a second before the bound", head, "success", freeTitle(1))
		r.later(time.Second)
		r.requireRun(t, "the second replica's pass at the bound", head, "action_required", "Not judged: #1 waits for the merge bot's groups")
	})

	t.Run("a fact the other replica read counts afresh", func(t *testing.T) {
		t.Parallel()
		r, first, second, head := twoReplicas(t)
		r.later(time.Second)
		r.requireNotJudged(t, "the first replica's pass", 1, "the merge bot's groups")
		r.h.Evaluator = second
		r.later(5 * time.Minute)
		r.requireFree(t, "the second replica's pass", 1)
		r.h.Evaluator = first
		r.later(bound)
		r.requireNotJudged(t, "the first replica's next pass", 1, "the merge bot's groups")
		r.requireRun(t, "the first replica's next pass", head, "success", freeTitle(1))
	})
}

// A pass that cannot read the merge bot's facts need not name the facts missing before it, so their
// times go on.
//
// Fails where that pass drops them: the required checks of #1 count from the pass after it, and nothing is
// posted at the bound.
func TestAPassWithoutTheBotsFactsKeepsTheOtherTimes(t *testing.T) {
	t.Parallel()
	const bound = 15 * time.Minute
	r := factWaitRig(t)
	r.issue("ACME-1", "ACME", 1, "0010")
	head := r.h.Commit(r.base, "#1 edits s.txt", map[string]string{"s.txt": "#1\n"})
	r.h.OpenLinked(1, "ACME-1", head, "b1", "main")
	r.h.Approve(1, head)
	r.h.Pass()
	r.requireNotJudged(t, "the first pass", 1, "the required checks of #1")
	bot := r.h.Evaluator.Bot
	r.h.Evaluator.Bot = botWithNoFacts{bot}
	r.later(10 * time.Minute)
	r.requireNotJudged(t, "with the bot's facts unread", 1, "the merge bot's groups")
	r.h.Evaluator.Bot = bot
	r.later(time.Minute)
	r.requireNotJudged(t, "with the bot's facts read again", 1, "the required checks of #1")
	r.requireNoRun(t, "with the bot's facts read again", head)
	r.later(bound - 11*time.Minute)
	r.requireRun(t, "at the bound", head, "action_required", "Not judged: #1 waits for its required checks")
}

// A pass that cannot read the merge bot's facts names other facts than those where a pull request
// lacks more facts than a replay takes, and each of them has the bound from that pass too.
//
// Fails where that pass records the bot's fact alone: the others have no time, count as missing for
// ever, and #9's success becomes Not judged at once.
func TestAPassWithoutTheBotsFactsWaitsForTheOtherFactsItNames(t *testing.T) {
	t.Parallel()
	r := factWaitRig(t)
	r.issue("ACME-9", "ACME", 1, "0090")
	head := r.open(9, "ACME-9", true, "s.txt")
	r.pass(true)
	r.requireRun(t, "alone", head, "success", freeTitle(9))
	for n := 1; n <= 5; n++ {
		key := fmt.Sprintf("ACME-%d", n)
		r.issue(key, "ACME", 1, fmt.Sprintf("00%d0", n))
		peer := r.h.Commit(r.base, fmt.Sprintf("#%d edits s.txt", n), map[string]string{"s.txt": fmt.Sprintf("#%d\n", n)})
		r.h.OpenLinked(n, key, peer, fmt.Sprintf("b%d", n), "main")
		r.h.Approve(n, peer)
	}
	r.h.Evaluator.Bot = botWithNoFacts{r.h.Evaluator.Bot}
	r.later(time.Second)
	r.requireNotJudged(t, "with five peers and the bot's facts unread", 9, "the required checks of #1")
	r.requireRun(t, "with five peers and the bot's facts unread", head, "success", freeTitle(9))
	r.later(mergewindow.GitHubReadBound)
	r.requireRun(t, "at the bound", head, "action_required", "Not judged: #9 waits for the required checks of #1")
}

// A hold the worker confirmed is posted at once and named, also while another conflict question of
// the pull request has no answer. The verdict stays Not judged, since what reads a hold's holders
// takes them as the whole list.
//
// Fails where the unanswered question makes the head wait: #3's success stays.
func TestAKnownHoldIsPostedWhileAnotherQuestionHasNoAnswer(t *testing.T) {
	t.Parallel()
	r := factWaitRig(t)
	files := map[int]string{1: "s.txt", 2: "t.txt", 3: "s.txt t.txt"}
	head := map[int]string{}
	for n := 1; n <= 3; n++ {
		key := fmt.Sprintf("ACME-%d", n)
		r.issue(key, "ACME", n, fmt.Sprintf("00%d0", n))
		head[n] = r.open(n, key, n == 3, strings.Fields(files[n])...)
	}
	r.pass(true)
	r.requireRun(t, "before #1 and #2 are approved", head[3], "success", freeTitle(3))

	worker := r.h.Evaluator.Worker
	r.h.Evaluator.Worker = workerWithoutAnswersOn(t, worker, head[2])
	r.h.Approve(1, head[1])
	r.h.Approve(2, head[2])
	r.later(time.Second)
	r.requireNotJudged(t, "with no answer about #2", 3, "the conflict of #3 with #2")
	run := r.requireRun(t, "with no answer about #2", head[3], "failure", "Held by #1")
	if run.Title != "Held by #1" || !strings.Contains(run.Summary, "#1 merges first") || !strings.Contains(run.Summary, "Not read yet: the conflict of #3 with #2") {
		t.Errorf("the check run is %+v, want it to name #1 as the holder and the question with no answer", run)
	}
	r.h.Evaluator.Worker = worker
	r.later(time.Minute)
	r.requireHeld(t, "with every answer", 3, 1, 2)
	r.requireRun(t, "with every answer", head[3], "failure", "Held by #1, #2")
}

// The check run names a holder of a pull request that is Not judged only where nothing unread can lift
// the hold: a pull request above it in its stack can lend it a higher rank once its facts are read,
// and another at its head can free the head.
func TestOnlyAHoldNoUnreadFactCanLiftIsNamed(t *testing.T) {
	t.Parallel()
	codeOwnersUnread := unreadChecks
	unreadPeers := func(peers int, with ...func(*mergewindow.PullRequest)) []mergewindow.PullRequest {
		prs := []mergewindow.PullRequest{pull(1, issueAt("ACME", 5)), pull(3, issueAt("ACME", 90), with...)}
		for n := 10; n < 10+peers; n++ {
			prs = append(prs, pull(n, issueAt("ACME", n), codeOwnersUnread))
		}
		return prs
	}
	unreadPeerEdges := []edge{{headOf(3), headOf(1)}}
	for n := 10; n < 20; n++ {
		unreadPeerEdges = append(unreadPeerEdges, edge{headOf(3), headOf(n)})
	}
	for _, row := range []struct {
		name       string
		prs        []mergewindow.PullRequest
		edges      []edge
		unanswered []edge
		subject    int
		title      string
	}{
		{"alone at its head, one question unanswered",
			[]mergewindow.PullRequest{pull(1, issueAt("ACME", 5)), pull(2, issueAt("ACME", 6)), pull(3, issueAt("ACME", 90))},
			[]edge{{headOf(3), headOf(1)}}, []edge{{headOf(3), headOf(2)}}, 3, "Held by #1"},
		{"a layer below an upper layer with an unread fact",
			[]mergewindow.PullRequest{pull(21, issueAt("ACME", 40), layerOf(9, "main")), pull(22, issueAt("ACME", 5), layerOf(9, "b21"), codeOwnersUnread),
				pull(23, issueAt("ACME", 20)), pull(24, issueAt("ACME", 21))},
			[]edge{{headOf(21), headOf(23)}}, []edge{{headOf(21), headOf(24)}}, 21, "Not judged: "},
		{"a layer above a lower layer with an unread fact",
			[]mergewindow.PullRequest{pull(20, issueAt("ACME", 5)), pull(30, issueAt("ACME", 10), layerOf(7, "main"), codeOwnersUnread), pull(31, issueAt("ACME", 10), layerOf(7, "b30"))},
			[]edge{{headOf(30), headOf(20)}}, []edge{{headOf(31), headOf(20)}}, 31, "Not judged: "},
		{"a stack whose facts are all read",
			[]mergewindow.PullRequest{pull(20, issueAt("ACME", 5)), pull(30, issueAt("ACME", 10), layerOf(7, "main")), pull(31, issueAt("ACME", 10), layerOf(7, "b30"))},
			[]edge{{headOf(30), headOf(20)}}, []edge{{headOf(31), headOf(20)}}, 31, "Held by #20"},
		{"a head another pull request shares",
			[]mergewindow.PullRequest{pull(20, issueAt("ACME", 5)), pull(30, issueAt("ACME", 10), layerOf(7, "main")), pull(31, issueAt("ACME", 10), layerOf(7, "b30")),
				pull(33, issueAt("ACME", 10), atHead(headOf(31)))},
			[]edge{{headOf(30), headOf(20)}}, []edge{{headOf(31), headOf(20)}}, 31, "Not judged: "},
		{"more unread peers than a replay takes", unreadPeers(5), unreadPeerEdges, nil, 3, "Held by #1"},
		{"more unread peers than a replay takes, below an upper layer with an unread fact",
			append(unreadPeers(5, layerOf(9, "main")), pull(4, issueAt("ACME", 1), layerOf(9, "b3"), codeOwnersUnread)), unreadPeerEdges, nil, 3, "Not judged: "},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := window(row.prs...)
			given := answer(s, row.edges...)
			for key, a := range given {
				if slices.Contains(row.unanswered, edge{key.Head, key.Protected}) {
					given[key] = deadlineError(a.Question)
				}
			}
			h, v := verdictOf(t, mergewindow.Evaluate(s, given).Heads, row.subject)
			want := "action_required"
			if strings.HasPrefix(row.title, "Held by ") {
				want = "failure"
			}
			if v.Kind != mergewindow.NotJudged || h.Conclusion != want || !strings.HasPrefix(h.Title, row.title) {
				t.Fatalf("#%d is kind %d in %+v, want Not judged with %s titled %q", row.subject, v.Kind, h, want, row.title)
			}
			if v.Named != nil {
				t.Errorf("#%d's partial hold names %v; want unknown names for its copied holder and unread text", row.subject, v.Named)
			}
		})
	}
}

// Times of before a stop count for nothing after it: with the window off for an hour, nothing says
// that a fact missing on both sides of the hour was missing in it.
//
// Fails where the stored times have no end: the first pass after the stop posts Not judged.
func TestTheTimesOfBeforeAStopAreDropped(t *testing.T) {
	t.Parallel()
	r := factWaitRig(t)
	r.issue("ACME-1", "ACME", 1, "0010")
	head := r.open(1, "ACME-1", true, "s.txt")
	r.pass(true)
	r.later(2 * time.Hour)
	r.h.Evaluator.Bot = botWithNoFacts{r.h.Evaluator.Bot}
	r.later(time.Second)
	r.requireNotJudged(t, "before the stop", 1, "the merge bot's groups")
	r.later(time.Hour)
	r.requireNotJudged(t, "after the stop", 1, "the merge bot's groups")
	r.requireRun(t, "after the stop", head, "success", freeTitle(1))
	r.later(15 * time.Minute)
	r.requireRun(t, "at the bound after the stop", head, "action_required", "Not judged: #1 waits for the merge bot's groups")
}

// A pass that cannot read the stored times posts nothing it is not sure of, has the
// repository judged again in a minute, and leaves the times as they were for the next pass that can.
//
// Fails without that minute: the input is complete until the facts, counted from the failed pass,
// reach the bound, so the pass a minute later judges nothing.
func TestAPassThatCannotReadTheTimesRunsAgainInAMinute(t *testing.T) {
	t.Parallel()
	r := factWaitRig(t)
	r.issue("ACME-1", "ACME", 1, "0010")
	head := r.h.Commit(r.base, "#1 edits s.txt", map[string]string{"s.txt": "#1\n"})
	r.h.OpenLinked(1, "ACME-1", head, "b1", "main")
	r.h.Approve(1, head)
	r.h.Pass()
	r.requireNotJudged(t, "the first pass", 1, "the required checks of #1")
	r.h.Exec(`alter table merge_window_passes rename column missing_facts to missing_facts_away`)
	r.later(15 * time.Minute)
	r.requireNoRun(t, "without the times", head)
	r.h.Exec(`alter table merge_window_passes rename column missing_facts_away to missing_facts`)
	r.later(time.Minute)
	r.requireRun(t, "with the times again", head, "action_required", "Not judged: #1 waits for its required checks")
}

// A pass that cannot write the stored times has the repository judged again in a minute too, and a
// fact first missed in it counts from that next pass.
//
// Fails without that minute: the next pass that judges the repository is the one at the bound, so
// the fact counts from there and nothing is posted.
func TestAPassThatCannotWriteTheTimesRunsAgainInAMinute(t *testing.T) {
	t.Parallel()
	r := factWaitRig(t)
	r.issue("ACME-1", "ACME", 1, "0010")
	head := r.h.Commit(r.base, "#1 edits s.txt", map[string]string{"s.txt": "#1\n"})
	r.h.OpenLinked(1, "ACME-1", head, "b1", "main")
	r.h.Approve(1, head)
	r.h.Exec(`create function refuse_missing_facts() returns trigger language plpgsql as $$ begin raise exception 'the column takes no write'; end $$`)
	r.h.Exec(`create trigger refuse_missing_facts before update of missing_facts on merge_window_passes for each row execute function refuse_missing_facts()`)
	r.h.Pass()
	r.requireNotJudged(t, "the pass that cannot write", 1, "the required checks of #1")
	r.requireNoRun(t, "the pass that cannot write", head)
	r.h.Exec(`drop trigger refuse_missing_facts on merge_window_passes`)
	r.later(time.Minute)
	r.requireNoRun(t, "a minute later", head)
	r.later(mergewindow.GitHubReadBound)
	r.requireRun(t, "a bound after that", head, "action_required", "Not judged: #1 waits for its required checks")
}

type unreadStackRig struct {
	h     *mergewindowtest.Harness
	mu    sync.Mutex
	last  mergewindow.Evaluation
	count int
}

func newUnreadStackRig(t *testing.T) *unreadStackRig {
	t.Helper()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Clock = clocktest.New(h.Clock.Now().UTC().Truncate(time.Microsecond))
	h.Evaluator.Clock = h.Clock
	h.ReadOnClock()
	h.RequireChecks("ci-ok", checknames.MergeWindowCheck)
	h.Evaluator.QueueCaps = mergewindow.QueueCaps{mergewindowtest.Repo: 2}
	base := h.Origin.SHA("main")
	lower := h.Commit(base, "#1 adds l.txt", map[string]string{"l.txt": "#1\n"})
	heads := map[int]string{1: lower, 2: h.Commit(lower, "#2 adds u.txt", map[string]string{"u.txt": "#2\n"})}
	for n := 3; n <= 4; n++ {
		heads[n] = h.Commit(base, fmt.Sprintf("#%d adds its own file", n), map[string]string{fmt.Sprintf("p%d.txt", n): fmt.Sprintf("#%d\n", n)})
	}
	for _, row := range []struct {
		n          int
		rank, onto string
	}{{1, "0050", "main"}, {2, "0030", "b1"}, {3, "0040", "main"}, {4, "0010", "main"}} {
		issue := fmt.Sprintf("ACME-%d", row.n)
		h.Issue(issue, "ACME", 2, row.rank)
		h.Open(row.n, issue, heads[row.n], fmt.Sprintf("b%d", row.n), row.onto)
		h.Approve(row.n, heads[row.n])
		h.Settle(row.n, heads[row.n])
	}
	h.Stack(1, 7, "main")
	h.GitHub.Edit(2, func(p *mergewindowtest.Pull) { p.Stack = &mergewindowtest.PullStack{} })
	r := &unreadStackRig{h: h}
	h.Evaluator.OnEvaluation = func(_ context.Context, _ string, _ mergewindow.Snapshot, e mergewindow.Evaluation) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.last, r.count = e, r.count+1
	}
	return r
}

func (r *unreadStackRig) judge() time.Time {
	r.h.Reconcile()
	now := r.h.Clock.Now()
	r.h.Exec(`update merge_window_repositories set read_at = $1`, now)
	r.h.Exec(`update merge_window_queues set read_at = $1`, now)
	return r.h.Pass()
}

func (r *unreadStackRig) judged() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.count
}

func (r *unreadStackRig) rerank(n int, rank string) {
	r.h.Issue(fmt.Sprintf("ACME-%d", n), "ACME", 2, rank)
}

func (r *unreadStackRig) require(t *testing.T, step string, n int, kind mergewindow.VerdictKind, unread string) {
	t.Helper()
	r.mu.Lock()
	e, count := r.last, r.count
	r.mu.Unlock()
	if count == 0 {
		t.Fatalf("%s: no pass judged the repository", step)
	}
	_, v := verdictOf(t, e.Heads, n)
	if v.Kind != kind || unread != "" && !slices.Contains(v.Unread, unread) {
		t.Fatalf("%s: #%d = kind %d on %q held by %v; want kind %d on %q", step, n, v.Kind, v.Unread, holderNumbers(v), kind, unread)
	}
}

// A stack that GitHub leaves unread at every judgement for GitHubReadBound holds, from then on,
// only its own layers and the pull requests that an outcome of it holds (unreadStackRig): #3 is Not
// judged on the stack of #2 until the bound, the first pass asks to run again by then, and #3 is
// Free from the bound on. The time stands in the repository's pass row, so it lasts from pass to
// pass; a judgement that finds the stack read ends it, so a later failure of the read starts a new
// wait.
//
// Fails where the time does not last from pass to pass: #3 is still Not judged at the bound.
func TestAStackUnreadAtEveryJudgementForTheReadBoundHoldsOnlyWhatAnOutcomeOfItHolds(t *testing.T) {
	t.Parallel()
	const fact = "the stack of #2"
	r := newUnreadStackRig(t)
	start := r.h.Clock.Now()
	if due := r.judge(); due.IsZero() || due.After(start.Add(mergewindow.GitHubReadBound)) {
		t.Errorf("the first pass asks to run again at %s, want no later than %s, when the stack of #2 reaches the bound", due, start.Add(mergewindow.GitHubReadBound))
	}
	r.require(t, "the first pass", 3, mergewindow.NotJudged, fact)
	r.require(t, "the first pass", 2, mergewindow.NotJudged, fact)
	r.h.Clock.Advance(mergewindow.GitHubReadBound - time.Second)
	r.judge()
	r.require(t, "a second before the bound", 3, mergewindow.NotJudged, fact)
	r.h.Clock.Advance(time.Second)
	r.judge()
	r.require(t, "at the bound", 3, mergewindow.Free, "")
	r.require(t, "at the bound", 2, mergewindow.NotJudged, fact)

	r.h.GitHub.Edit(2, func(p *mergewindowtest.Pull) { p.Stack = nil })
	r.h.Clock.Advance(time.Second)
	r.judge()
	r.require(t, "the stack of #2 read as none", 3, mergewindow.Free, "")
	r.h.GitHub.Edit(2, func(p *mergewindowtest.Pull) { p.Stack = &mergewindowtest.PullStack{} })
	r.h.Clock.Advance(time.Second)
	r.judge()
	r.require(t, "the stack of #2 unread again", 3, mergewindow.NotJudged, fact)
}

// The times stacks have been unread from stand in the repository's pass row
// (merge_window_passes.unread_stacks), with the input of the judgement that wrote them, in the
// statement that makes that input the pending one. A read-only judgement writes them too, since the
// end of a wait changes the verdicts its decision journal records. A pass that cannot read them,
// here because the column holds a value of another shape, or cannot write them, judges nothing and
// has the repository judged again within a minute, and a stack then counts from the next
// judgement. A pass that cannot mint the Checks token judges nothing and starts no time, so a stack
// counts from the first judgement; it keeps each time that already runs, so a refused mint on a
// replica with no token does not start a running wait again. A judgement by a build that writes no
// times leaves them as they were, though it may have read the stack, so the next judgement starts
// each wait again.
//
// Fails where a read-only judgement writes no time, where a pass judges without reading or writing
// the times, where a wait counts from a pass that judged nothing, where a refused mint ends a wait
// that runs, or where times outlast a judgement that wrote none.
func TestTheTimesStacksAreUnreadFromStandInThePassRow(t *testing.T) {
	t.Parallel()
	const fact = "the stack of #2"
	t.Run("a read-only judgement writes them", func(t *testing.T) {
		t.Parallel()
		r := newUnreadStackRig(t)
		r.h.Evaluator.ReadOnly = true
		start := r.h.Clock.Now()
		r.judge()
		var stored struct {
			Input string               `json:"input"`
			Since map[string]time.Time `json:"since"`
		}
		if err := r.h.Store.Pool.QueryRow(t.Context(), `select coalesce(unread_stacks, '{}') from merge_window_passes where repo = $1`, mergewindowtest.Repo).Scan(&stored); err != nil {
			t.Fatalf("read the times stacks are unread from: %v", err)
		}
		if stored.Input == "" || len(stored.Since) != 1 || !stored.Since["2"].Equal(start) {
			t.Fatalf("the read-only judgement wrote %+v, want its input and the stack of #2 unread from %s", stored, start)
		}
	})
	t.Run("a pass that cannot read them judges nothing and runs again in a minute", func(t *testing.T) {
		t.Parallel()
		r := newUnreadStackRig(t)
		r.judge()
		judged := r.judged()
		r.h.Exec(`update merge_window_passes set unread_stacks = '{"input": 5}' where repo = $1`, mergewindowtest.Repo)
		r.rerank(4, "0009")
		r.h.Clock.Advance(time.Minute)
		now := r.h.Clock.Now()
		due := r.judge()
		if got := r.judged(); got != judged {
			t.Fatalf("the pass that cannot read the times judged the repository %d more time(s), want none", got-judged)
		}
		if due.IsZero() || due.After(now.Add(time.Minute)) {
			t.Fatalf("the pass that cannot read the times asks to run again at %s, want no later than %s", due, now.Add(time.Minute))
		}
		r.h.Exec(`update merge_window_passes set unread_stacks = null where repo = $1`, mergewindowtest.Repo)
		r.h.Clock.Advance(time.Minute)
		r.judge()
		if r.judged() == judged {
			t.Fatalf("the pass that reads the times again judged nothing")
		}
		r.require(t, "with the times again", 3, mergewindow.NotJudged, fact)
	})
	t.Run("a pass that cannot write them judges nothing and runs again in a minute", func(t *testing.T) {
		t.Parallel()
		r := newUnreadStackRig(t)
		r.h.Exec(`create function refuse_unread_stacks() returns trigger language plpgsql as $$
			begin if new.unread_stacks is not null then raise exception 'the column takes no write'; end if; return new; end $$`)
		r.h.Exec(`create trigger refuse_unread_stacks before insert or update on merge_window_passes for each row execute function refuse_unread_stacks()`)
		start := r.h.Clock.Now()
		due := r.judge()
		if judged := r.judged(); judged != 0 {
			t.Fatalf("the pass that cannot write the times judged the repository %d time(s), want none", judged)
		}
		if due.IsZero() || due.After(start.Add(time.Minute)) {
			t.Fatalf("the pass that cannot write the times asks to run again at %s, want no later than %s", due, start.Add(time.Minute))
		}
		r.h.Exec(`drop trigger refuse_unread_stacks on merge_window_passes`)
		r.h.Clock.Advance(time.Minute)
		r.judge()
		r.h.Clock.Advance(mergewindow.GitHubReadBound - time.Minute)
		r.judge()
		r.require(t, "a bound after the pass that could not write", 3, mergewindow.NotJudged, fact)
		r.h.Clock.Advance(time.Minute)
		r.judge()
		r.require(t, "a bound after the next pass", 3, mergewindow.Free, "")
	})
	t.Run("a pass that cannot mint the Checks token starts no wait", func(t *testing.T) {
		t.Parallel()
		r := newUnreadStackRig(t)
		r.h.Reconcile()
		r.h.GitHub.RefuseCheckMints(mergewindowtest.Repo, http.StatusBadGateway, 1)
		r.h.Pass()
		if judged := r.judged(); judged != 0 {
			t.Fatalf("the pass whose mint GitHub refused judged the repository %d time(s), want none", judged)
		}
		r.h.Clock.Advance(time.Minute)
		r.judge()
		r.require(t, "the first judgement", 3, mergewindow.NotJudged, fact)
		r.h.Clock.Advance(mergewindow.GitHubReadBound - time.Minute)
		r.judge()
		r.require(t, "a bound after the pass whose mint GitHub refused", 3, mergewindow.NotJudged, fact)
		r.h.Clock.Advance(time.Minute)
		r.judge()
		r.require(t, "a bound after the first judgement", 3, mergewindow.Free, "")
	})
	t.Run("a pass that cannot mint the Checks token keeps the waits that run", func(t *testing.T) {
		t.Parallel()
		r := newUnreadStackRig(t)
		start := r.h.Clock.Now()
		r.judge()
		r.require(t, "the first judgement", 3, mergewindow.NotJudged, fact)
		fresh := replica(r.h.Evaluator)
		fresh.QueueCaps, fresh.OnEvaluation = r.h.Evaluator.QueueCaps, r.h.Evaluator.OnEvaluation
		r.h.Evaluator = fresh
		r.rerank(4, "0009")
		r.h.Clock.Advance(time.Minute)
		r.h.GitHub.RefuseCheckMints(mergewindowtest.Repo, http.StatusBadGateway, 1)
		judged := r.judged()
		r.judge()
		if got := r.judged(); got != judged {
			t.Fatalf("the pass whose mint GitHub refused judged the repository %d more time(s), want none", got-judged)
		}
		r.h.Clock.Advance(time.Minute)
		r.judge()
		if r.judged() == judged {
			t.Fatalf("the replica judged nothing after the refused mint")
		}
		r.require(t, "the judgement after the refused mint", 3, mergewindow.NotJudged, fact)
		r.h.Clock.Advance(mergewindow.GitHubReadBound - 2*time.Minute - time.Second)
		r.judge()
		r.require(t, "a second before a bound after the first judgement", 3, mergewindow.NotJudged, fact)
		r.h.Clock.Advance(time.Second)
		r.judge()
		if now := r.h.Clock.Now(); !now.Equal(start.Add(mergewindow.GitHubReadBound)) {
			t.Fatalf("UNKNOWN: the clock reads %s, want a bound after the first judgement, %s", now, start.Add(mergewindow.GitHubReadBound))
		}
		r.require(t, "a bound after the first judgement", 3, mergewindow.Free, "")
	})
	t.Run("a judgement that writes no times starts each wait again", func(t *testing.T) {
		t.Parallel()
		r := newUnreadStackRig(t)
		r.judge()
		r.h.Clock.Advance(mergewindow.GitHubReadBound)
		r.judge()
		r.require(t, "at the bound", 3, mergewindow.Free, "")
		r.h.Exec(`update merge_window_passes set completed = 'the input of a build that writes no times', pending = '' where repo = $1`, mergewindowtest.Repo)
		r.h.Clock.Advance(time.Second)
		r.judge()
		r.require(t, "after a judgement that wrote no times", 3, mergewindow.NotJudged, fact)
		r.h.Clock.Advance(mergewindow.GitHubReadBound)
		r.judge()
		r.require(t, "a bound after that", 3, mergewindow.Free, "")
	})
}

func workerWithoutAnswersOn(t *testing.T, worker *conflicts.Client, protected string) *conflicts.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var asked conflicts.Request
		if err := json.NewDecoder(req.Body).Decode(&asked); err != nil {
			t.Errorf("read the request to the conflict worker: %v", err)
		}
		res, err := worker.Conflicts(req.Context(), asked)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		for k, a := range res.Answers {
			if a.Question.Protected == protected {
				res.Answers[k] = deadlineError(a.Question)
			}
		}
		_ = json.NewEncoder(w).Encode(res)
	}))
	t.Cleanup(server.Close)
	return conflicts.NewClient(server.URL, server.Client())
}

// Where a ruleset requires the window's check, a missing fact waits for GitHubReadBound as it does
// where no rule requires the check: #1 is free and its check passed, then the merge bot's facts are
// not read, and the posted check stays as it is until that fact has been missing for the bound;
// then the check says Not judged and names the fact. The merge bot takes nothing on a check kept so
// (TestMergeWindowMissingFact's bot_takes_nothing_on_kept_check).
//
// Fails where a required check posts Not judged before the bound.
func TestARequiredCheckWaitsForAFact(t *testing.T) {
	t.Parallel()
	r := factWaitRig(t)
	r.h.RequireChecks("ci-ok", checknames.MergeWindowCheck)
	r.issue("ACME-1", "ACME", 1, "0010")
	head := r.open(1, "ACME-1", true, "s.txt")
	r.pass(true)
	before := r.requireRun(t, "the first pass", head, "success", freeTitle(1))
	keeps := func(step string) {
		t.Helper()
		if after := r.requireRun(t, step, head, before.Conclusion, before.Title); after != before {
			t.Fatalf("%s: the check run changed from %+v to %+v", step, before, after)
		}
	}
	r.h.Evaluator.Bot = botWithNoFacts{r.h.Evaluator.Bot}
	r.later(time.Second)
	r.requireNotJudged(t, "with the bot's facts unread", 1, "the merge bot's groups")
	keeps("with the bot's facts unread")
	r.later(mergewindow.GitHubReadBound - time.Second)
	keeps("a second before the bound")
	r.later(time.Second)
	r.requireRun(t, "at the bound", head, "action_required", "Not judged: #1 waits for the merge bot's groups")
}

// In the cutover setup, the merge bot is on and main's rulesets require ci-ok, merge-bot from the
// bot's App and merge-window from Dispatch's own App. GitHub's rollup shows the window's own runs:
// #1's success and #2's failure, "Held by #1". #1 holds #2 and #2 has the merge-window:held label.
// #1 is then pushed with its GitHub facts unread. Until that fact has been missing for
// GitHubReadBound, #2's check run and its label stay as they are; at the bound the check says Not
// judged and the label goes. Readiness counts no merge-window run of Dispatch's own App, so #2's own
// failed merge-window check does not make it unready.
//
// Fails where readiness counts a pull request's own merge-window run: #2 is then not ready, it gets
// no wait for its peer's read, and its label goes at once.
func TestTheCutoverKeepsTheHeldLabelWhileAPeersFactIsMissing(t *testing.T) {
	t.Parallel()
	r, labels := missingFactRig(t)
	r.h.PinChecks(mergewindow.MergeBotApp, checknames.MergeBotCheck)
	r.h.PinChecks(mergewindowtest.DispatchApp, checknames.MergeWindowCheck)
	r.h.RequireChecks("ci-ok", checknames.MergeBotCheck, checknames.MergeWindowCheck)
	r.issue("ACME-1", "ACME", 1, "A")
	r.issue("ACME-2", "ACME", 2, "M")
	holder := r.open(1, "ACME-1", true, "s.txt")
	lower := r.open(2, "ACME-2", true, "s.txt")
	r.h.CI.Add(holder, cievidence.CheckRun{ID: 9001, Name: checknames.MergeWindowCheck, AppID: mergewindowtest.DispatchApp, CheckSuiteID: 3,
		Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess})
	r.h.SettleAsRecorded(1, holder)
	r.h.CI.Add(lower, cievidence.CheckRun{ID: 9002, Name: checknames.MergeWindowCheck, AppID: mergewindowtest.DispatchApp, CheckSuiteID: 3,
		Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionFailure})
	r.h.SettleAsRecorded(2, lower)
	r.pass(true)
	r.requireHeld(t, "the first pass", 2, 1)
	requireWrites(t, "the first pass", labels, "add "+mergewindowtest.Repo+" #2")
	before := r.requireRun(t, "the first pass", lower, "failure", "Held by #1")
	keeps := func(step string) {
		t.Helper()
		if after := r.requireRun(t, step, lower, before.Conclusion, before.Title); after != before {
			t.Fatalf("%s: the check run changed from %+v to %+v", step, before, after)
		}
		requireWrites(t, step, labels)
	}
	r.h.PushUnread(1, r.h.Commit(holder, "#1 edits s.txt again", map[string]string{"s.txt": "#1 again\n"}))
	r.h.Pass()
	r.requireNotJudged(t, "the push of #1", 2, "the GitHub facts of #1 at its current head and base")
	keeps("the push of #1")
	r.later(mergewindow.GitHubReadBound - time.Second)
	keeps("a second before the bound")
	r.later(time.Second)
	r.requireRun(t, "at the bound", lower, "action_required",
		"Not judged: #2 waits for whether #1 holds it; the GitHub facts of #1 at its current head and base")
	requireWrites(t, "at the bound", labels, "remove "+mergewindowtest.Repo+" #2")
}

type botWithNoFacts struct{ mergewindow.BotView }

func (botWithNoFacts) Facts(context.Context, mergewindow.Snapshot) (*mergewindow.BotFacts, error) {
	return nil, errors.New("canceling statement due to statement timeout")
}

// A read the window has owed one pull request for longer than GitHubReadBound posts Not judged at
// the first pass that sees it, naming since when: the fact was missing from the time the read was
// owed, so it waits no second bound. A read owed for less than the bound changes nothing.
//
// Fails where the wait counts from the first pass that sees the fact: that pass posts nothing.
func TestAReadOwedPastTheBoundPostsNotJudgedAtOnce(t *testing.T) {
	t.Parallel()
	r := factWaitRig(t)
	r.issue("ACME-1", "ACME", 1, "0010")
	head := r.open(1, "ACME-1", true, "s.txt")
	r.pass(true)
	r.requireRun(t, "the first pass", head, "success", freeTitle(1))
	owed := r.h.Clock.Now()
	r.h.Exec(`insert into merge_window_repairs (repo, number, reason, owed_at, read_owed) values ($1, 1, 'marker', $2, true)`, mergewindowtest.Repo, owed)
	r.later(mergewindow.GitHubReadBound - time.Second)
	r.requireRun(t, "a second before the bound", head, "success", freeTitle(1))
	r.later(2 * time.Second)
	r.requireRun(t, "past the bound", head, "action_required",
		"Not judged: #1 waits for its GitHub facts, not read since "+owed.UTC().Format(time.RFC3339))
}
