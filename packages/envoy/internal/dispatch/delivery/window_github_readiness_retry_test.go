package delivery

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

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
// again with no wake to come. Each run in a row that leaves it uncovered asks to run again after
// twice the wait of the run before, from a minute up to an hour, and a run before that time does not
// read it.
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
	want := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute, time.Hour, time.Hour}
	var waits []time.Duration
	due := clk.Now()
	for run := range want {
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
	if !slices.Equal(waits, want) {
		t.Fatalf("after each uncovered read in a row the repair asked to run again after %v; want %v", waits, want)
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
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 160 * time.Second,
		5 * time.Minute, 5 * time.Minute}
	var waits []time.Duration
	for range want {
		wait := readinessConflictAsked(t, r, clk)
		waits = append(waits, wait)
		clk.Advance(wait)
	}
	if !slices.Equal(waits, want) {
		t.Fatalf("the repair asks again after %v; want %v", waits, want)
	}
	fake.mu.Lock()
	fake.base = "base-2"
	pull["baseRef"] = map[string]any{"target": map[string]any{"oid": "base-2"}}
	pull["baseRefOid"] = "base-2"
	fake.mu.Unlock()
	if wait := readinessConflictAsked(t, r, clk); wait != want[0] {
		t.Fatalf("after a read at a new base the repair asks again in %v, want %v", wait, want[0])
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

// The readiness repair runs again at the time its own read asked for (readinessRetryAt), so that
// read wakes nobody. A wake would run the repair again after windowWakeGap, and a pull request that
// stays due after the repair's read whatever time it asked for, as one that GitHub answers with no
// target branch, would be read every 2 seconds.
// #7 is a Legion task's pull request, as only a Legion task's UNKNOWN owes the repair a read.
//
// Fails where each write of a read that owes the repair a read wakes the repair, the repair's own
// writes included.
func TestTheReadinessRepairsOwnReadWakesNobody(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	clk := clocktest.New(windowTestStart)
	r, fake := newReadinessTestReconcileWithClock(t, clk)
	seedNativeReadinessSubject(t, r)
	fake.pulls = []map[string]any{nativeReadinessTestPull("UNKNOWN")}
	primeReadiness(t, r)
	wait := readinessConflictAsked(t, r, clk)
	if wait <= 0 {
		t.Fatalf("setup: after a sweep that got UNKNOWN the repair asks again in %v", wait)
	}
	clk.Advance(wait)
	conn := listenConn(t, ctx, r.pool, MergeWindowRefreshChannel)
	reads := readinessReadsOfSeven(fake)
	next, err := r.refreshGitHubReadiness(ctx)
	if err != nil || readinessReadsOfSeven(fake) == reads {
		t.Fatalf("setup: the repair at %v did not read #7, due then: %v", clk.Now(), err)
	}
	if !readinessRetryOwed(t, r, "acme/widgets", 7) || next.IsZero() || !next.After(clk.Now()) {
		t.Fatalf("control: the repair's read of UNKNOWN owes no later read of #7, or asks to run again at %v", next)
	}
	if got := notificationsBeforeMarker(t, ctx, r.pool, conn, MergeWindowRefreshChannel); len(got) != 0 {
		t.Fatalf("the repair's own read of UNKNOWN woke the repair %d times; it runs again at %v by its own timer", len(got), next)
	}
}

func readinessSnapshotOfSeven(t *testing.T, ctx context.Context, r *WindowReconcile) (mergewindow.PullRequest, mergewindow.Readiness) {
	t.Helper()
	return readinessSnapshotOfSevenAt(t, ctx, r, gitAsGitHub)
}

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

// GitHub can answer MERGEABLE with a test merge of the head on an older commit of the default
// branch: where the branch moves faster than GitHub computes test merges, the merge it shows lags
// the branch for hours (#21295 and #21012 on 2027-01-01). GitHub's conflict result decides no
// admission, since the git worker answers the conflict with the tip, so the read keeps no GitHub
// conflict result there and asks GitHub nothing more about that commit: it keeps its facts at the
// tip that it saw, and the sweep is complete. #7 is ready on the git worker's clean answer at that
// tip, also as a member of a staging that passed, and out on the git worker's conflict there. A
// landing's member counts only a read at the tip it lands on, so where Dispatch's record of the tip
// is still the older commit, the member is unread and the repair reads it again.
//
// Fails where an older test merge decides anything: where the read keeps GitHub's answer at that
// commit, a landing's member is held until GitHub catches up with the tip.
func TestAReadThatGetsATestMergeOfAnOlderBaseKeepsNoGitHubConflictResult(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ baseRefOID, head string }{
		"base_of_the_pull_request": {baseRefOID: "older-base", head: "head-7"},
		"between_base_and_tip":     {baseRefOID: "oldest-base", head: "head-7"},
		"another_head":             {baseRefOID: "oldest-base", head: "previous-head"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			pull := readinessTestPull("MERGEABLE", "older-base")
			pull["baseRefOid"] = c.baseRefOID
			pull["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 1)
			pull["potentialMergeCommit"].(map[string]any)["parents"].(map[string]any)["nodes"].([]any)[1] =
				map[string]any{"oid": c.head}
			fake.pulls = []map[string]any{pull}
			fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			if err := r.sweepGitHubReadiness(ctx); err != nil {
				t.Fatalf("a test merge of an older base left the sweep incomplete: %v", err)
			}
			clean := map[string]conflicts.Verdict{"base": conflicts.VerdictClean, "older-base": conflicts.VerdictClean}
			p, got := readinessSnapshotOfSevenGit(t, ctx, r, clean)
			if o := p.GitHubReadiness; o == nil || o.Conflict != "UNKNOWN" || o.Base != "base" || o.HeadChecks == nil ||
				o.Rules == nil || o.Review != "APPROVED" {
				t.Fatalf("the read did not keep #7's facts at the tip it saw, without GitHub's conflict result: %+v", o)
			}
			if !got.Ready {
				t.Fatalf("#7 = %+v with the git worker's clean answer at the tip; want it ready", got)
			}
			fake.mu.Lock()
			compared := slices.Contains(fake.comparisons, "base...older-base")
			fake.mu.Unlock()
			if compared {
				t.Fatal("the read asked GitHub whether the test merge's base is in the default branch, for a result that decides nothing")
			}
			var tip string
			if err := r.pool.QueryRow(ctx, `select sha from workflow_task_readiness_base_tips
				where repo = 'acme/widgets' and base_ref = 'main'`).Scan(&tip); err != nil || tip != "base" {
				t.Fatalf("the read recorded %q as the tip of main (%v), want the tip it read: base", tip, err)
			}
			if _, err := r.pool.Exec(ctx, `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, verdict)
				values ('acme/widgets', gen_random_uuid(), gen_random_uuid(), 'base', '[{"number":7,"head":"head-7"}]', '[]', 'passed')`); err != nil {
				t.Fatal(err)
			}
			if p, got := readinessSnapshotOfSevenGit(t, ctx, r, clean); p.ReadinessBeforePush || !got.Ready {
				t.Fatalf("a landing's member with its read at the tip = %+v (counted as before a push: %t); want it ready", got, p.ReadinessBeforePush)
			}
			conflict := map[string]conflicts.Verdict{"base": conflicts.VerdictChangeConflictsBase}
			if _, got := readinessSnapshotOfSevenGit(t, ctx, r, conflict); got.Ready || got.Unread != "" {
				t.Fatalf("a landing's member that git answers conflicts with the tip = %+v; want it out", got)
			}
			if _, err := r.pool.Exec(ctx, `update merge_window_repositories set base_sha = 'older-base' where repo = 'acme/widgets'`); err != nil {
				t.Fatal(err)
			}
			if p, got := readinessSnapshotOfSevenGit(t, ctx, r, clean); got.Ready || got.Fact != mergewindow.UnreadState || p.ReadinessBeforePush {
				t.Fatalf("a landing's member counts a read at another commit than Dispatch takes for the tip: %+v", got)
			}
			reads := readinessReadsOfSeven(fake)
			if _, err := r.refreshGitHubReadiness(ctx); err != nil || readinessReadsOfSeven(fake) == reads {
				t.Fatalf("the repair did not read the landing's member again: %d reads, %v", readinessReadsOfSeven(fake)-reads, err)
			}
		})
	}
}

// On another base branch than the default one, a test merge of an older commit gives no conflict
// result either, and the read keeps its facts at the tip that it saw.
func TestATestMergeOfAnOlderCommitOfAnotherBaseBranchKeepsNoConflictResult(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	pull := readinessTestPull("MERGEABLE", "older-base")
	pull["baseRefName"], pull["baseRefOid"] = "release", "older-base"
	fake.pulls = []map[string]any{pull}
	primeReadiness(t, r)
	if got := readGitHubReadinessTest(t, r); got["conflict"] != "UNKNOWN" || got["base"] != "base" || got["base_ref"] != "release" {
		t.Fatalf("a test merge of an older commit of release counted as a conflict result: %v", got)
	}
}

func olderBaseReadinessPull(fake *windowTestGitHub, tip string) map[string]any {
	pull := readinessTestPull("MERGEABLE", "older-base")
	pull["baseRefOid"] = "older-base"
	pull["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 1)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	pull["baseRef"] = map[string]any{"target": map[string]any{"oid": tip}}
	fake.base = tip
	fake.pulls = []map[string]any{pull}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
	return pull
}

func moveReadinessTip(fake *windowTestGitHub, pull map[string]any, tip string) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.base = tip
	pull["baseRef"] = map[string]any{"target": map[string]any{"oid": tip}}
}

func olderBaseComparisons(fake *windowTestGitHub) []string {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	asked := slices.DeleteFunc(slices.Clone(fake.comparisons), func(pair string) bool { return !strings.Contains(pair, "older-base") })
	fake.comparisons = nil
	return asked
}

// GitHub can keep a test merge of the head on an older commit of the default branch for hours while
// the branch moves on. The readiness read keeps no GitHub conflict result there, since the git
// worker answers the conflict, so no read asks GitHub's comparison about that commit: not the first
// read, and none of the reads of 12 later passes, at the same tip and after the branch moves on.
//
// Fails where a readiness read asks GitHub whether the test merge's base is in the default branch:
// #21494 asked once a pass, about 880 comparisons an hour for legion and agent-infra on 2027-01-01.
func TestATestMergeThatGitHubKeepsAsksGitHubNoComparison(t *testing.T) {
	t.Parallel()
	for name, firstTip := range map[string]string{"older_than_the_tip": "base", "seen_as_the_tip": "older-base"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			pull := olderBaseReadinessPull(fake, firstTip)
			primeReadiness(t, r)
			asked := olderBaseComparisons(fake)
			readAt := readGitHubReadinessTest(t, r)["read_at"]
			for sweep := 1; sweep <= 12; sweep++ {
				tip := firstTip
				if sweep > 6 {
					tip = fmt.Sprintf("base-%d", sweep-5)
					moveReadinessTip(fake, pull, tip)
				}
				if err := r.sweepGitHubReadiness(ctx); err != nil {
					t.Fatalf("sweep %d is incomplete: %v", sweep, err)
				}
				asked = append(asked, olderBaseComparisons(fake)...)
				conflict := "UNKNOWN"
				if tip == "older-base" {
					conflict = "MERGEABLE"
				}
				got := readGitHubReadinessTest(t, r)
				if got["read_at"] == readAt || got["base"] != tip || got["conflict"] != conflict {
					t.Fatalf("sweep %d did not read #7 again at %s with GitHub's conflict result %s (read before at %v): %v", sweep, tip, conflict, readAt, got)
				}
				readAt = got["read_at"]
			}
			if len(asked) != 0 {
				t.Fatalf("the first read and 12 more sweeps asked GitHub %d comparisons, %q; want none", len(asked), asked)
			}
		})
	}
}

// The readiness repair reads a landing's member again at each run, every 2 seconds, while
// Dispatch's record of the tip is another commit than the base of the member's facts. Each read
// gets the test merge that the first read got, on an older commit of the branch, and none of them
// asks GitHub's comparison.
//
// Fails where a readiness read asks GitHub about the test merge's base: 30 comparisons a minute for
// one member.
func TestTheRepairsReadsOfALandingsMemberAskGitHubNoComparison(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	clk := clocktest.New(windowTestStart)
	r, fake := newReadinessTestReconcileWithClock(t, clk)
	olderBaseReadinessPull(fake, "base")
	primeReadiness(t, r)
	asked := olderBaseComparisons(fake)
	if _, err := r.pool.Exec(ctx, `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, verdict)
		values ('acme/widgets', gen_random_uuid(), gen_random_uuid(), 'base', '[{"number":7,"head":"head-7"}]', '[]', 'passed')`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `update merge_window_repositories set base_sha = 'older-base' where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 30; run++ {
		reads := readinessReadsOfSeven(fake)
		next, err := r.refreshGitHubReadiness(ctx)
		if err != nil {
			t.Fatalf("run %d of the repair: %v", run, err)
		}
		if readinessReadsOfSeven(fake) <= reads {
			t.Fatalf("run %d of the repair did not read the landing's member", run)
		}
		asked = append(asked, olderBaseComparisons(fake)...)
		if wait := next.Sub(clk.Now()); next.IsZero() || wait > windowWakeGap {
			t.Fatalf("run %d of the repair asks for the next run in %v, want within %v", run, wait, windowWakeGap)
		}
		clk.Advance(windowWakeGap)
	}
	if len(asked) != 0 {
		t.Fatalf("the first read and 30 runs of the repair, each of which read the landing's member, asked GitHub %d comparisons, %q; want none", len(asked), asked)
	}
}

// Facts that Dispatch holds about the default branch change nothing in how a readiness read treats
// GitHub's test merge of an older commit of the branch: after a rewrite of the branch that Dispatch
// recorded, while Dispatch owes a move of the branch, and where the facts of a merged or an open
// pull request, read after a rewrite, hold that commit as their base, the read keeps no GitHub
// conflict result at that commit and asks GitHub's comparison nothing.
//
// Fails where such facts let a read keep GitHub's answer at the older commit, or where the read asks
// GitHub whether the branch holds that commit.
func TestFactsOfTheDefaultBranchMakeAReadAskGitHubNoComparison(t *testing.T) {
	t.Parallel()
	const rewrite = `insert into merge_window_base_force_pushes (repo, base_ref, pushed_at, invalidated_at)
		values ('acme/widgets', 'main', $1, $1)`
	const otherRead = `insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
		values ('acme/widgets', 9, 'head-9', jsonb_build_object('head', 'head-9', 'base_ref', 'main', 'base', 'older-base',
			'conflict', 'MERGEABLE', 'read_at', $1::timestamptz + interval '1 microsecond'))`
	const merged = `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, checked_at)
		values ('acme/widgets', 9, 'head-9', 'branch-9', 'main', 'merged', $1)`
	for name, steps := range map[string][]string{
		"rewrite_recorded":                  {rewrite},
		"move_owed":                         {`insert into merge_window_base_moves_owed (repo, base_ref, owed_at) values ('acme/widgets', 'main', $1)`},
		"merged_pull_request_after_rewrite": {rewrite, otherRead, merged},
		"open_pull_request_after_rewrite":   {rewrite, otherRead},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			pull := olderBaseReadinessPull(fake, "base")
			primeReadiness(t, r)
			asked := olderBaseComparisons(fake)
			var at time.Time
			if err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&at); err != nil {
				t.Fatal(err)
			}
			for _, sql := range steps {
				if _, err := r.pool.Exec(ctx, sql, at); err != nil {
					t.Fatal(err)
				}
			}
			moveReadinessTip(fake, pull, "base-2")
			swept := r.sweepGitHubReadiness(ctx)
			asked = append(asked, olderBaseComparisons(fake)...)
			if len(asked) != 0 {
				t.Errorf("the reads asked GitHub %d comparisons, %q; want none", len(asked), asked)
			}
			if got := readGitHubReadinessTest(t, r); got["conflict"] != "UNKNOWN" || got["base"] != "base-2" {
				t.Fatalf("the read after the change kept GitHub's answer at the older commit, or no read at base-2 (sweep %v): %v", swept, got)
			}
		})
	}
}

// The two kinds of wait share no count: a Legion task subject whose conflict result GitHub left open
// for many reads, and whose next read stays uncovered, is read again as after a first uncovered read.
// The first open question after that uncovered read starts its own count again too. Only a task
// subject asks GitHub for its conflict result (TestReadinessAsksGitHubForNoConflictResult).
//
// Fails where an uncovered read goes on with the count of the open questions before it: it then
// waits up to an hour (windowReadinessRetry's cap), not a minute.
func TestReadinessRepairCountsUncoveredReadsApartFromConflictQuestions(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(windowTestStart)
	r, fake := newReadinessTestReconcileWithClock(t, clk)
	seedNativeReadinessSubject(t, r)
	pull := nativeReadinessTestPull("UNKNOWN")
	fake.pulls = []map[string]any{pull}
	fake.direct[7] = pull
	fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
	primeReadiness(t, r)
	wait := readinessConflictAsked(t, r, clk)
	for range 8 {
		clk.Advance(wait)
		wait = readinessConflictAsked(t, r, clk)
	}
	if wait != windowReadinessSweepInterval {
		t.Fatalf("setup: after nine open questions the repair asks again in %v, want %v", wait, windowReadinessSweepInterval)
	}
	deliverRulesetWake(t, r)
	settleRulesetWake(t, r)
	read := func(refused bool) time.Duration {
		t.Helper()
		fake.mu.Lock()
		fake.rulesRefused = refused
		fake.mu.Unlock()
		reads := readinessReadsOfSeven(fake)
		next, _ := r.refreshGitHubReadiness(t.Context())
		if readinessReadsOfSeven(fake) == reads {
			t.Fatal("setup: the repair did not read #7, whose facts are owed")
		}
		return next.Sub(clk.Now())
	}
	wait = read(true)
	if wait <= 0 || wait > windowReadinessRetry.Base {
		t.Fatalf("the first uncovered read after the open questions asks again in %v, want within %v", wait, windowReadinessRetry.Base)
	}
	clk.Advance(wait)
	if got := read(false); got <= 0 || got > windowConflictRetry.Base {
		t.Fatalf("the first open question after an uncovered read asks again in %v, want within %v", got, windowConflictRetry.Base)
	}
}

// A title edit at the same head and base makes a Legion task subject's facts unread again, and the
// first conflict question after it asks again 5 seconds later, as the first question did.
//
// Fails where the questions before the edit keep their count: the question after the edit then
// waits longer than each question before it, up to 5 minutes.
func TestAnEditStartsTheConflictQuestionsAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	clk := clocktest.New(windowTestStart)
	r, fake := newReadinessTestReconcileWithClock(t, clk)
	seedNativeReadinessSubject(t, r)
	pull := nativeReadinessTestPull("UNKNOWN")
	fake.pulls = []map[string]any{pull}
	fake.direct[7] = pull
	fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
	primeReadiness(t, r)
	wait := readinessConflictAsked(t, r, clk)
	for range 4 {
		clk.Advance(wait)
		wait = readinessConflictAsked(t, r, clk)
	}
	if wait <= windowConflictRetry.Base {
		t.Fatalf("setup: after five open questions the repair asks again in %v, want later than %v", wait, windowConflictRetry.Base)
	}
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(),
		windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	if _, err := in.route(ctx, nil, windowBodyEnvelope(t, "edited-7", "pr.7", "pull_request",
		windowPullRequestBody("edited", 7, "head-7", "2026-09-03T12:03:00Z", 3, 40, 2))); err != nil {
		t.Fatal(err)
	}
	if got := readGitHubReadinessTest(t, r); got["head"] != "head-7" || got["base"] != "base" {
		t.Fatalf("setup: after the edit #7's observation is %v, want head-7 at base", got)
	}
	reads := readinessReadsOfSeven(fake)
	got := readinessConflictAsked(t, r, clk)
	if readinessReadsOfSeven(fake) == reads {
		t.Fatal("setup: the repair did not read #7 after the edit")
	}
	if got <= 0 || got > windowConflictRetry.Base {
		t.Fatalf("the first open question after an edit asks again in %v, want within %v", got, windowConflictRetry.Base)
	}
}
