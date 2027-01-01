package delivery

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// readinessReadsOfSeven is how many times the fake GitHub has answered a read of #7.
func readinessReadsOfSeven(fake *windowTestGitHub) int {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.initialReads[7]
}

// A read after a ruleset wake can keep the rules and still leave a pull request uncovered, as where
// GitHub's check rollup answers another commit than the head. The facts then stay owed: the
// readiness repair reads the pull request again on its own, with no wake to come, at the time it
// asked for, though the pull request had no fence before the wake.
//
// Fails where only a read that kept no rules makes the facts owed (Retry): the facts that kept the
// rules are newer than the wake and the repair never selects the pull request again.
func TestReadinessRepairReadsAgainAfterAWakesReadAnsweredAnotherCommitsChecks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	clk := clocktest.New(windowTestStart)
	r, fake := newReadinessTestReconcileWithClock(t, clk)
	pull := readinessTestPull("MERGEABLE", "base")
	fake.pulls = []map[string]any{pull}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
	primeReadiness(t, r)
	var fenced bool
	if err := r.pool.QueryRow(ctx, `select github_readiness_fence is not null from pull_request_window_facts
		where repo = 'acme/widgets' and number = 7`).Scan(&fenced); err != nil || fenced {
		t.Fatalf("setup: #7 holds a fence before the wake (%t, %v), want none", fenced, err)
	}
	deliverRulesetWake(t, r)
	settleRulesetWake(t, r)
	fake.mu.Lock()
	pull["statusCheckRollup"] = readinessCheckRollup("head-6", "ci-ok", "COMPLETED", "SUCCESS", 1)
	fake.mu.Unlock()
	next, _ := r.refreshGitHubReadiness(ctx)
	if required := readinessRequired(t, r); !slices.Equal(required, []string{"ci-ok"}) {
		t.Fatalf("setup: the read whose check rollup answered another commit stored the rules %v, want [ci-ok]", required)
	}
	if checks := readGitHubReadinessTest(t, r)["head_checks"]; checks != nil {
		t.Fatalf("setup: the read whose check rollup answered another commit stored the head's checks %v", checks)
	}
	fake.mu.Lock()
	pull["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 2)
	fake.mu.Unlock()
	reads := readinessReadsOfSeven(fake)
	if next.After(clk.Now()) {
		clk.Set(next)
	}
	_, _ = r.refreshGitHubReadiness(ctx)
	if again := readinessReadsOfSeven(fake); again == reads {
		t.Fatalf("after a read that kept the rules and not the head's checks, the next repair at %v did not ask GitHub for #7", clk.Now())
	}
	checks, _ := readGitHubReadinessTest(t, r)["head_checks"].(map[string]any)
	if checks["commit"] != "head-7" {
		t.Fatalf("the repair's read after the check rollup answered the head stored the head's checks %v, want those of head-7", checks)
	}
}

// A pull request whose read stays uncovered stays owed to the readiness repair, which reads it
// again with no wake to come. Each run in a row that leaves it uncovered asks to run again later
// than the run before, as the window's own passes wait (mergewindow.passRetryAfter), and a run
// before that time does not read it.
//
// Fails where the repair asks to run again a fixed time after each uncovered read: a pull request
// that no read covers, as one whose head has more check contexts than a read takes, is then read
// again every minute with no end.
func TestReadinessRepairWaitsLongerAfterEachUncoveredReadInARow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	clk := clocktest.New(windowTestStart)
	r, fake := newReadinessTestReconcileWithClock(t, clk)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
	primeReadiness(t, r)
	deliverRulesetWake(t, r)
	settleRulesetWake(t, r)
	fake.mu.Lock()
	fake.rulesRefused = true
	fake.mu.Unlock()
	var waits []time.Duration
	due := clk.Now()
	for run := range 4 {
		clk.Set(due)
		reads := readinessReadsOfSeven(fake)
		next, _ := r.refreshGitHubReadiness(ctx)
		if readinessReadsOfSeven(fake) == reads {
			t.Fatalf("run %d of the repair, at %v, did not read #7, whose facts stay owed", run+1, due)
		}
		if !next.After(due) {
			t.Fatalf("run %d of the repair left #7 uncovered and asked to run again at %v, not after %v", run+1, next, due)
		}
		waits = append(waits, next.Sub(due))
		due = next
	}
	for i := 1; i < len(waits); i++ {
		if waits[i] <= waits[i-1] {
			t.Fatalf("after each uncovered read in a row the repair asked to run again after %v; want each wait longer than the one before", waits)
		}
	}
	clk.Set(due.Add(-time.Second))
	reads := readinessReadsOfSeven(fake)
	_, _ = r.refreshGitHubReadiness(ctx)
	if readinessReadsOfSeven(fake) != reads {
		t.Fatalf("a run of the repair at %v, before the time %v it asked for, read #7 again; waits %v", clk.Now(), due, waits)
	}
}

// The readiness repair judges which facts are due and which later time to ask for by one time, taken
// before it selects them: a pull request whose asked time (retry_at) falls while the run reads others
// is not due at the selection, so the run asks for that time.
//
// Fails where the repair takes the time again after its rules read and asks only for times after
// that one: a retry_at between the two times is neither read nor asked for.
func TestReadinessRepairAsksForARetryTimeThatFallsDuringItsRun(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	clk := clocktest.New(windowTestStart)
	r, fake := newReadinessTestReconcileWithClock(t, clk)
	seedWindowHead(t, ctx, r.pool, "acme/widgets", 8, "main")
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base"), windowTestPull(8, "main")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	// #8's own read is not the subject: its facts are #7's, stored below.
	_ = r.sweepGitHubReadiness(ctx)
	if readGitHubReadinessTest(t, r) == nil {
		t.Fatal("setup: the sweep stored no facts of #7")
	}
	if _, err := r.pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha)
		values ('acme/widgets', 8, 'head-8') on conflict do nothing`); err != nil {
		t.Fatalf("setup: a facts row of #8: %v", err)
	}
	now := clk.Now()
	asked := now.Add(10 * time.Second)
	tag, err := r.pool.Exec(ctx, `update pull_request_window_facts f set github_readiness = s.github_readiness,
			github_readiness_invalidated_at = null,
			github_readiness_fence = jsonb_build_object('head', f.head_sha, 'retry', true, 'retries', 1,
				'retry_at', case f.number when 7 then $1::timestamptz else $2::timestamptz end)
		from pull_request_window_facts s
		where f.repo = 'acme/widgets' and f.number in (7, 8) and s.repo = f.repo and s.number = 7
			and exists (select from pull_request_heads h where lower(h.repo) = f.repo and h.number = f.number and h.state = 'open')`,
		now, asked)
	if err != nil || tag.RowsAffected() != 2 {
		t.Fatalf("setup: owe #7 a retry now and #8 one at %v: %v (%d open rows)", asked, err, tag.RowsAffected())
	}
	fake.mu.Lock()
	fake.readinessRuleTime = func(string) { clk.Set(clk.Now().Add(30 * time.Second)) }
	fake.mu.Unlock()
	reads := readinessReadsOfSeven(fake)
	next, _ := r.refreshGitHubReadiness(ctx)
	if readinessReadsOfSeven(fake) == reads {
		t.Fatalf("setup: the repair at %v did not read #7, due then", now)
	}
	if next.IsZero() || next.After(asked) {
		t.Fatalf("the repair that started at %v and read the rules until %v asked to run again at %v, not by #8's asked time %v", now, clk.Now(), next, asked)
	}
}

// A read the readiness repair owes that stores nothing, as where GitHub's batch does not answer the
// pull request, leaves the facts owed with no asked time: the repair asks to run again after
// windowReadinessRetryAfter.
//
// Fails where the repair asks to run again only at the asked times reads stored, so a pull request
// whose read stored nothing waits for a wake that may never come.
func TestReadinessRepairAsksAgainAfterAnOwedReadThatStoredNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	clk := clocktest.New(windowTestStart)
	r, fake := newReadinessTestReconcileWithClock(t, clk)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
	primeReadiness(t, r)
	deliverRulesetWake(t, r)
	settleRulesetWake(t, r)
	fake.mu.Lock()
	fake.omitDirect = map[int]bool{7: true}
	fake.mu.Unlock()
	reads := readinessReadsOfSeven(fake)
	before := clk.Now()
	next, err := r.refreshGitHubReadiness(ctx)
	if readinessReadsOfSeven(fake) == reads {
		t.Fatalf("setup: the repair at %v did not ask GitHub for #7, owed by the wake", before)
	}
	if next.IsZero() || next.After(before.Add(windowReadinessRetryAfter)) {
		t.Fatalf("after a read of #7 that GitHub did not answer (%v) the repair asked to run again at %v; want by %v", err, next, before.Add(windowReadinessRetryAfter))
	}
}

func readinessConflictAsked(t *testing.T, r *WindowReconcile, clk *clocktest.Fake) time.Duration {
	t.Helper()
	next, err := r.refreshGitHubReadiness(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if next.IsZero() {
		return 0
	}
	return next.Sub(clk.Now())
}

// seedNativeReadinessSubject makes #7 a Legion task subject (seedNativeConflictReadinessSubject), and
// nativeReadinessTestPull is GitHub's answer for it with the task's pull request IDs and
// GitHub's conflict result mergeable at base.
func seedNativeReadinessSubject(t *testing.T, r *WindowReconcile) {
	t.Helper()
	seedWindowRepository(t, t.Context(), r.pool)
	seedReadinessCoverage(t, r)
	seedNativeConflictReadinessSubject(t, r, "acme/widgets")
}

func nativeReadinessTestPull(mergeable string) map[string]any {
	p := readinessTestPull(mergeable, "base")
	p["baseRefOid"] = "base"
	p["fullDatabaseId"] = "700"
	p["repository"] = map[string]any{"fullDatabaseId": "300"}
	return p
}

// A Legion task subject's evidence still takes GitHub's own conflict result: the task workflow
// answers YES only where GitHub answers MERGEABLE (workflowstore's forPull). GitHub computes that
// result only once it is asked, and answers UNKNOWN until then. A sweep that gets UNKNOWN for a task
// subject covers it, so the repository's clock moves, and the readiness repair asks again a few
// seconds later with no event to come. The answer ends the questions. A pull request that is no task
// subject asks for no such read (TestReadinessAsksGitHubForNoConflictResult).
//
// Fails where GitHub's UNKNOWN for a task subject asks for no later read (Retry): the task waits for
// the next sweep, five minutes later.
func TestReadinessRepairAsksAgainForATaskSubjectsConflictResultGitHubHadNotComputed(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{"MERGEABLE", "CONFLICTING"} {
		t.Run(answer, func(t *testing.T) {
			t.Parallel()
			clk := clocktest.New(windowTestStart)
			r, fake := newReadinessTestReconcileWithClock(t, clk)
			seedNativeReadinessSubject(t, r)
			pull := nativeReadinessTestPull("UNKNOWN")
			fake.pulls = []map[string]any{pull}
			fake.direct[7] = pull
			primeReadiness(t, r)
			var complete bool
			if err := r.pool.QueryRow(t.Context(), `select github_readiness_complete_at is not null from merge_window_repositories
				where repo = 'acme/widgets'`).Scan(&complete); err != nil || !complete {
				t.Fatalf("an UNKNOWN conflict result kept the sweep incomplete: %t, %v", complete, err)
			}
			if got := readGitHubReadinessTest(t, r)["conflict"]; got != "UNKNOWN" {
				t.Fatalf("setup: the sweep stored the conflict result %v, want UNKNOWN", got)
			}
			reads := readinessReadsOfSeven(fake)
			wait := readinessConflictAsked(t, r, clk)
			if wait <= 0 || wait > 5*time.Second || readinessReadsOfSeven(fake) != reads {
				t.Fatalf("after a sweep that got UNKNOWN for the task subject the repair asks again in %v, with %d reads at once; want within 5s and none at once",
					wait, readinessReadsOfSeven(fake)-reads)
			}
			fake.mu.Lock()
			maps.Copy(pull, nativeReadinessTestPull(answer))
			fake.mu.Unlock()
			clk.Advance(wait)
			if again := readinessConflictAsked(t, r, clk); again != 0 {
				t.Errorf("after GitHub's answer the repair asks again in %v, want never", again)
			}
			if got := readGitHubReadinessTest(t, r)["conflict"]; got != answer {
				t.Fatalf("the second question stored the conflict result %v, want %s", got, answer)
			}
			reads = readinessReadsOfSeven(fake)
			clk.Advance(time.Hour)
			if readinessConflictAsked(t, r, clk); readinessReadsOfSeven(fake) != reads {
				t.Fatal("a later run of the repair read an answered pull request again")
			}
		})
	}
}

// A task subject's conflict result that never comes is asked for later each time, at most at the
// sweep's own interval, and a new base starts the waits again, since GitHub drops its answer there.
//
// Fails where each read that gets UNKNOWN again asks after the same time, or where a read at a new
// base keeps the longer wait of the old base.
func TestReadinessRepairAsksLaterEachTimeForATaskSubjectsConflictResultThatNeverComes(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(windowTestStart)
	r, fake := newReadinessTestReconcileWithClock(t, clk)
	seedNativeReadinessSubject(t, r)
	pull := nativeReadinessTestPull("UNKNOWN")
	fake.pulls = []map[string]any{pull}
	fake.direct[7] = pull
	primeReadiness(t, r)
	waits := []time.Duration{readinessConflictAsked(t, r, clk)}
	for range 8 {
		clk.Advance(waits[len(waits)-1])
		waits = append(waits, readinessConflictAsked(t, r, clk))
	}
	if waits[0] <= 0 || waits[0] > 5*time.Second {
		t.Fatalf("the repair's first wait is %v, want within 5s; waits %v", waits[0], waits)
	}
	for i := 1; i < len(waits); i++ {
		if waits[i] < waits[i-1] || waits[i] == waits[i-1] && waits[i] != windowReadinessSweepInterval {
			t.Fatalf("the repair asks again after %v; want longer each time up to %v", waits, windowReadinessSweepInterval)
		}
	}
	if last := waits[len(waits)-1]; last != windowReadinessSweepInterval {
		t.Fatalf("the repair's last wait is %v, want the sweep's %v; waits %v", last, windowReadinessSweepInterval, waits)
	}
	fake.mu.Lock()
	fake.base = "base-2"
	pull["baseRef"] = map[string]any{"target": map[string]any{"oid": "base-2"}}
	pull["baseRefOid"] = "base-2"
	fake.mu.Unlock()
	clk.Advance(waits[len(waits)-1])
	if wait := readinessConflictAsked(t, r, clk); wait <= 0 || wait > 5*time.Second {
		t.Fatalf("after a read at a new base the repair asks again in %v, want within 5s", wait)
	}
}

// A task subject that GitHub's other answers keep out needs no conflict result: the task workflow
// answers NO or nothing there whatever GitHub's conflict result, so an UNKNOWN asks for no later read.
//
// Fails where the targeted read of GitHub's conflict result also asks for a task subject that
// cannot land.
func TestReadinessRepairAsksNoConflictResultOfATaskSubjectThatCannotLand(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(map[string]any){
		"draft":             func(p map[string]any) { p["isDraft"] = true },
		"review_required":   func(p map[string]any) { p["reviewDecision"] = "REVIEW_REQUIRED" },
		"changes_requested": func(p map[string]any) { p["reviewDecision"] = "CHANGES_REQUESTED" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clk := clocktest.New(windowTestStart)
			r, fake := newReadinessTestReconcileWithClock(t, clk)
			seedNativeReadinessSubject(t, r)
			pull := nativeReadinessTestPull("UNKNOWN")
			change(pull)
			fake.pulls = []map[string]any{pull}
			fake.direct[7] = pull
			primeReadiness(t, r)
			if got := readGitHubReadinessTest(t, r)["conflict"]; got != "UNKNOWN" {
				t.Fatalf("setup: the sweep stored the conflict result %v, want UNKNOWN", got)
			}
			reads := readinessReadsOfSeven(fake)
			if wait := readinessConflictAsked(t, r, clk); wait != 0 || readinessReadsOfSeven(fake) != reads {
				t.Fatalf("the repair asks again in %v after %d reads, want no question", wait, readinessReadsOfSeven(fake)-reads)
			}
		})
	}
}

// GitHub's conflict result counts for nothing in the window's readiness: Dispatch's git worker
// answers the conflict with main. So a sweep covers #7, a pull request that is no Legion task
// subject, whatever GitHub answers, or before it has computed an answer (""), also where GitHub's
// other answers would keep #7 out, and the readiness repair asks GitHub no later read for that
// answer, neither at once nor when the base moves. Nor does the sweep wake the repair, which sleeps
// with no end while nothing is owed. The rows where GitHub answers MERGEABLE are the controls: they
// asked nothing before this change either. A task subject's evidence still takes GitHub's answer
// (TestReadinessRepairAsksAgainForATaskSubjectsConflictResultGitHubHadNotComputed).
//
// Fails where GitHub's UNKNOWN makes a read due (windowConflictRetry) or wakes the repair for a pull
// request that is no task subject.
func TestReadinessAsksGitHubForNoConflictResult(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, answer string
		change       func(map[string]any)
	}{
		{"unknown", "UNKNOWN", nil},
		{"not_computed", "", nil},
		{"conflicting", "CONFLICTING", nil},
		{"mergeable", "MERGEABLE", nil},
		{"unknown_draft", "UNKNOWN", func(p map[string]any) { p["isDraft"] = true }},
		{"unknown_review_required", "UNKNOWN", func(p map[string]any) { p["reviewDecision"] = "REVIEW_REQUIRED" }},
		{"unknown_changes_requested", "UNKNOWN", func(p map[string]any) { p["reviewDecision"] = "CHANGES_REQUESTED" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			clk := clocktest.New(windowTestStart)
			r, fake := newReadinessTestReconcileWithClock(t, clk)
			pull := readinessTestPull(tc.answer, "base")
			if tc.change != nil {
				tc.change(pull)
			}
			fake.pulls = []map[string]any{pull}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			readAt := func() string {
				var at string
				if err := r.pool.QueryRow(ctx, `select coalesce((select github_readiness->>'read_at' from pull_request_window_facts
					where repo = 'acme/widgets' and number = 7), '')`).Scan(&at); err != nil {
					t.Fatal(err)
				}
				return at
			}
			before := readAt()
			clk.Advance(time.Second)
			conn := listenConn(t, ctx, r.pool, MergeWindowRefreshChannel)
			if err := r.sweepGitHubReadiness(ctx); err != nil {
				t.Fatalf("GitHub's conflict result %q kept the sweep incomplete: %v", tc.answer, err)
			}
			if got := notifiedBeforeMarker(t, ctx, r.pool, conn, MergeWindowRefreshChannel); got != nil {
				t.Fatalf("a sweep that got GitHub's conflict result %q woke the repair: %+v", tc.answer, got)
			}
			if after := readAt(); after == "" || after == before {
				t.Fatalf("UNKNOWN: the sweep stored no read of #7 (read at %q, before %q), so no read was checked", after, before)
			}
			reads := readinessReadsOfSeven(fake)
			if wait := readinessConflictAsked(t, r, clk); wait != 0 || readinessReadsOfSeven(fake) != reads {
				t.Fatalf("after GitHub's conflict result %q the repair asks again in %v, with %d reads at once; want no question",
					tc.answer, wait, readinessReadsOfSeven(fake)-reads)
			}
			fake.mu.Lock()
			fake.base = "base-2"
			pull["baseRef"] = map[string]any{"target": map[string]any{"oid": "base-2"}}
			fake.mu.Unlock()
			clk.Advance(windowReadinessSweepInterval)
			if err := r.sweepGitHubReadiness(ctx); err != nil {
				t.Fatalf("the sweep at the new base: %v", err)
			}
			reads = readinessReadsOfSeven(fake)
			if wait := readinessConflictAsked(t, r, clk); wait != 0 || readinessReadsOfSeven(fake) != reads {
				t.Fatalf("after a read at a new base the repair asks again in %v, with %d reads at once; want no question",
					wait, readinessReadsOfSeven(fake)-reads)
			}
		})
	}
}

func readinessSnapshotOfSeven(t *testing.T, ctx context.Context, r *WindowReconcile) (mergewindow.PullRequest, mergewindow.Readiness) {
	t.Helper()
	return readinessSnapshotOfSevenAt(t, ctx, r, gitAsGitHub)
}

// readinessSnapshotOfSevenGit is #7 and its readiness with the git worker's answer for #7's head at
// the snapshot's base from answers, by base, whatever GitHub's own conflict result.
func readinessSnapshotOfSevenGit(t *testing.T, ctx context.Context, r *WindowReconcile, answers map[string]conflicts.Verdict) (mergewindow.PullRequest, mergewindow.Readiness) {
	t.Helper()
	return readinessSnapshotOfSevenAt(t, ctx, r, func(s mergewindow.Snapshot) mergewindow.Snapshot {
		s.PullRequests = slices.Clone(s.PullRequests)
		for k := range s.PullRequests {
			p := &s.PullRequests[k]
			p.GitConflict = nil
			if verdict, given := answers[s.BaseSHA]; given {
				p.GitConflict = &mergewindow.GitConflict{Head: p.Head, Base: s.BaseSHA, Branch: s.DefaultBranch, Verdict: verdict}
			}
		}
		return s
	})
}

func readinessSnapshotOfSevenAt(t *testing.T, ctx context.Context, r *WindowReconcile, git func(mergewindow.Snapshot) mergewindow.Snapshot) (mergewindow.PullRequest, mergewindow.Readiness) {
	t.Helper()
	s, err := NewAttributor().LoadEveryWindowSnapshot(ctx, r.pool, "acme/widgets", windowSnapshotNow(t, ctx, r.pool))
	if err != nil {
		t.Fatal(err)
	}
	s = git(s)
	i := slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 7 })
	if i < 0 {
		t.Fatalf("the snapshot holds no #7: %+v", s.PullRequests)
	}
	return s.PullRequests[i], mergewindow.GitHubAdmission(s.PullRequests[i], s.BaseSHA, s.Producer, mergewindow.BranchRulesAdmission)
}

// A push to the default branch keeps a pull request's last GitHub read, its rules, reviews and
// checks at its head, until a newer read replaces it, so a push takes no judged pull request out.
// A member of a staging that passed is about to land: it counts only at the head it lands on, so
// the push leaves it unread and the repair reads it there at once. The conflict with main is the git
// worker's answer at each base: GitHub answers CONFLICTING after the push and counts for nothing,
// and a git conflict at the new base takes the pull request out.
func TestAPushToTheDefaultBranchKeepsTheLastConflictResultOutsideALanding(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	pull := readinessTestPull("MERGEABLE", "base")
	pull["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 1)
	fake.pulls = []map[string]any{pull}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
	primeReadiness(t, r)
	clean := map[string]conflicts.Verdict{"base": conflicts.VerdictClean, "base-2": conflicts.VerdictClean}
	if _, got := readinessSnapshotOfSevenGit(t, ctx, r, clean); !got.Ready {
		t.Fatalf("setup: #7 is not ready before the push: %+v", got)
	}
	in := &Intake{pool: r.pool, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
		heldDurable: heldDurable{tuning: tuningFor(t)}}
	fake.mu.Lock()
	fake.base = "base-2"
	maps.Copy(pull, readinessTestPull("CONFLICTING", "base-2"))
	pull["baseRef"] = map[string]any{"target": map[string]any{"oid": "base-2"}}
	pull["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 1)
	fake.mu.Unlock()
	if _, err := in.route(ctx, nil, windowBodyEnvelope(t, "base-push", "push.branch.main", "push", windowPushBody("base", "base-2", "unrelated.txt"))); err != nil {
		t.Fatal(err)
	}
	reads := readinessReadsOfSeven(fake)
	if _, err := r.refreshGitHubReadiness(ctx); err != nil || readinessReadsOfSeven(fake) != reads {
		t.Fatalf("a push to the default branch owed a read of #7 outside a landing: %d reads, %v", readinessReadsOfSeven(fake)-reads, err)
	}
	if p, got := readinessSnapshotOfSevenGit(t, ctx, r, clean); !p.ReadinessBeforePush || !got.Ready {
		t.Fatalf("after the push #7 = %+v with its earlier read counted: %t; want it ready as before", got, p.ReadinessBeforePush)
	}
	if _, err := r.pool.Exec(ctx, `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits)
		values ('acme/widgets', gen_random_uuid(), gen_random_uuid(), 'base-2', '[{"number":7,"head":"head-7"}]', '[]')`); err != nil {
		t.Fatal(err)
	}
	if _, got := readinessSnapshotOfSevenGit(t, ctx, r, clean); !got.Ready {
		t.Fatalf("a staging that still runs took #7's last answer away: %+v", got)
	}
	if _, err := r.pool.Exec(ctx, `update merge_bot_stagings set verdict = 'passed' where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	if p, got := readinessSnapshotOfSevenGit(t, ctx, r, clean); p.ReadinessBeforePush || got.Ready || got.Fact != mergewindow.UnreadState {
		t.Fatalf("a landing's member counts its read of the earlier base: %+v, %t", got, p.ReadinessBeforePush)
	}
	if _, err := r.refreshGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	p, got := readinessSnapshotOfSevenGit(t, ctx, r, clean)
	if !got.Ready || p.ReadinessBeforePush || p.GitHubReadiness.Base != "base-2" || p.GitHubReadiness.Conflict != "CONFLICTING" {
		t.Fatalf("the repair's read at the new base, where GitHub answers CONFLICTING and git merges #7 clean, is %+v, %+v; want it ready", got, p.GitHubReadiness)
	}
	conflict := map[string]conflicts.Verdict{"base": conflicts.VerdictClean, "base-2": conflicts.VerdictChangeConflictsBase}
	if p, got := readinessSnapshotOfSevenGit(t, ctx, r, conflict); got.Ready || got.Unread != "" || !p.GitConflictsAt("base-2") {
		t.Fatalf("a git conflict at the new base left #7 %+v; want it out for the conflict", got)
	}
}

// One batch that GitHub fails leaves the pull requests of the other batches of a run of the
// readiness repair with their answers. The run still reports the failure.
//
// Fails where any failed batch but one that leaves a pull request uncovered ends the run: the
// batches after it are not read.
func TestReadinessRepairReadsTheOtherBatchesAfterOneFails(t *testing.T) {
	t.Parallel()
	const first, pulls = 7, windowReadinessCheckBatch + 5
	ctx := t.Context()
	clk := clocktest.New(windowTestStart)
	r, fake := newReadinessTestReconcileWithClock(t, clk)
	fake.pulls = nil
	for n := first; n < first+pulls; n++ {
		seedWindowHead(t, ctx, r.pool, "acme/widgets", n, "main")
		head := fmt.Sprintf("head-%d", n)
		p := readinessTestPull("MERGEABLE", "base")
		p["number"], p["headRefOid"], p["headRefName"] = n, head, fmt.Sprintf("branch-%d", n)
		p["potentialMergeCommit"] = map[string]any{"oid": "test-merge-" + head, "statusCheckRollup": nil,
			"parents": map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": head}}}}
		fake.pulls = append(fake.pulls, p)
	}
	primeReadiness(t, r)
	coverage := readinessCoverage(t, r)
	var before time.Time
	if err := r.pool.QueryRow(ctx, `update pull_request_window_facts set github_readiness_invalidated_at = clock_timestamp()
		where repo = 'acme/widgets' and number >= $1 returning clock_timestamp()`, first).Scan(&before); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.refuseBatchOf = first
	fake.mu.Unlock()
	if _, err := r.refreshGitHubReadiness(ctx); err == nil {
		t.Fatal("a run whose first batch failed reported no error")
	}
	var again, failed int
	if err := r.pool.QueryRow(ctx, `select count(*) filter (where (github_readiness->>'read_at')::timestamptz > $2),
		count(*) filter (where (github_readiness->>'read_at')::timestamptz <= $2)
		from pull_request_window_facts where repo = 'acme/widgets' and number >= $1`, first, before).Scan(&again, &failed); err != nil {
		t.Fatal(err)
	}
	if again != pulls-windowReadinessCheckBatch || failed != windowReadinessCheckBatch {
		t.Fatalf("beside a failed batch %d pull requests were read again and %d were not, want %d and %d",
			again, failed, pulls-windowReadinessCheckBatch, windowReadinessCheckBatch)
	}
	if after := readinessCoverage(t, r); coverage == nil || after == nil || !after.Equal(*coverage) {
		t.Fatalf("a run with a failed batch moved the coverage from %v to %v", coverage, after)
	}
}

// A run that reads a landing's member asks for the next run after windowWakeGap, but not where
// GitHub fails the batch: the run then asks again after windowReadinessRetryAfter.
//
// Fails where a failed batch that no longer ends the run asks for the landing's next read as a read
// that GitHub answered does: a batch that GitHub keeps failing is then asked for every 2 seconds.
func TestALandingsBatchThatGitHubFailsIsNotReadAgainAtOnce(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		refuse int
		want   time.Duration
	}{
		"GitHub answers the batch": {0, windowWakeGap},
		"GitHub fails the batch":   {7, windowReadinessRetryAfter},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clk := clocktest.New(windowTestStart)
			r, fake := newReadinessTestReconcileWithClock(t, clk)
			fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
			fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
			primeReadiness(t, r)
			if _, err := r.pool.Exec(t.Context(), `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, verdict)
				values ('acme/widgets', gen_random_uuid(), gen_random_uuid(), 'base', '[{"number":7,"head":"head-7"}]', '[]', 'passed')`); err != nil {
				t.Fatal(err)
			}
			if _, err := r.pool.Exec(t.Context(), `update pull_request_window_facts set github_readiness_invalidated_at = clock_timestamp()
				where repo = 'acme/widgets' and number = 7`); err != nil {
				t.Fatal(err)
			}
			fake.mu.Lock()
			fake.refuseBatchOf = tc.refuse
			fake.mu.Unlock()
			next, err := r.refreshGitHubReadiness(t.Context())
			if got := next.Sub(clk.Now()); (err != nil) != (tc.refuse != 0) || got != tc.want {
				t.Fatalf("the repair asks again in %v, want %v (error %v)", got, tc.want, err)
			}
		})
	}
}

// A run in which a batch of a landing failed asks for no run after windowWakeGap, also where GitHub
// answered another batch of the landing: the failed batch is still due and sorts first at the next run.
//
// Fails where only the failed batch itself asks for no run after windowWakeGap: the batch that GitHub
// keeps failing is then read every 2 seconds, as the batch GitHub answered asks.
func TestALandingsFailedBatchIsNotReadAgainAtOnceBesideAnotherBatchOfIt(t *testing.T) {
	t.Parallel()
	const first, pulls = 7, windowReadinessCheckBatch + 1
	const last = first + pulls - 1
	ctx := t.Context()
	clk := clocktest.New(windowTestStart)
	r, fake := newReadinessTestReconcileWithClock(t, clk)
	fake.pulls = nil
	for n := first; n <= last; n++ {
		seedWindowHead(t, ctx, r.pool, "acme/widgets", n, "main")
		head := fmt.Sprintf("head-%d", n)
		p := readinessTestPull("MERGEABLE", "base")
		p["number"], p["headRefOid"], p["headRefName"] = n, head, fmt.Sprintf("branch-%d", n)
		p["potentialMergeCommit"] = map[string]any{"oid": "test-merge-" + head, "statusCheckRollup": nil,
			"parents": map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": head}}}}
		fake.pulls = append(fake.pulls, p)
	}
	primeReadiness(t, r)
	if _, err := r.pool.Exec(ctx, `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, verdict)
		select 'acme/widgets', gen_random_uuid(), gen_random_uuid(), 'base',
			jsonb_agg(jsonb_build_object('number', n, 'head', 'head-' || n) order by n), '[]', 'passed'
		from generate_series($1::int, $2::int) n`, first, last); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set github_readiness_invalidated_at = clock_timestamp()
		where repo = 'acme/widgets' and number >= $1`, first); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.refuseBatchOf = first
	reads := fake.initialReads[last]
	fake.mu.Unlock()
	next, err := r.refreshGitHubReadiness(ctx)
	fake.mu.Lock()
	again := fake.initialReads[last] - reads
	fake.mu.Unlock()
	if err == nil || again == 0 {
		t.Fatalf("setup: the run read #%d %d times beside the failed batch (error %v), want a read and the failure", last, again, err)
	}
	if got := next.Sub(clk.Now()); got <= windowWakeGap {
		t.Fatalf("a run with a failed batch of a landing asks again in %v, want later than %v", got, windowWakeGap)
	}
}
