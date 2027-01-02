package delivery

import (
	"context"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// readinessReadsOfSeven is how many times the fake GitHub has answered a read of #7.
func readinessReadsOfSeven(fake *windowTestGitHub) int {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.initialReads[7]
}

type readinessAnchor struct {
	stored, at time.Time
}

// readinessAnchors keeps, by pull request, the last wait the repair stored (hearReadinessAsked).
// since is the database time of the last shift of the test's times (readinessShiftTimes): a wait
// stored after it was stored at the test clock's present time.
type readinessAnchors struct {
	mu    sync.Mutex
	rows  map[int]readinessAnchor
	since time.Time
}

var readinessAnchorsOf sync.Map

func hearReadinessAsked(t *testing.T, r *WindowReconcile) {
	t.Helper()
	anchors := &readinessAnchors{rows: map[int]readinessAnchor{}}
	readinessAnchorsOf.Store(r, anchors)
	t.Cleanup(func() { readinessAnchorsOf.Delete(r) })
	setReadinessAsked(t, r, func(number int, stored time.Time) {
		anchors.mu.Lock()
		defer anchors.mu.Unlock()
		anchors.rows[number] = readinessAnchor{stored, r.clock.Now()}
	})
}

func readinessAnchorsFor(r *WindowReconcile) *readinessAnchors {
	if anchors, ok := readinessAnchorsOf.Load(r); ok {
		return anchors.(*readinessAnchors)
	}
	return &readinessAnchors{}
}

func readinessRefresh(ctx context.Context, t *testing.T, r *WindowReconcile) (time.Time, error) {
	t.Helper()
	next, err := r.refreshGitHubReadiness(ctx)
	rows, queryErr := r.pool.Query(t.Context(), windowReadinessDue+`
		select d.number, nullif(d.due_at, '-infinity'), clock_timestamp(),
			(f.github_readiness_fence->>'retry_from')::timestamptz,
			(f.github_readiness_fence->>'head_repair_held_at')::timestamptz
		from due d left join pull_request_window_facts f on f.repo = d.repo and f.number = d.number
		where d.due_at is not null`,
		r.readiness, windowReadinessRetry, windowReadinessRefusedRetry, windowColdReadAge)
	if queryErr != nil {
		t.Fatal(queryErr)
	}
	due, queryErr := pgx.CollectRows(rows, func(row pgx.CollectableRow) (readinessDueRow, error) {
		var d readinessDueRow
		return d, row.Scan(&d.number, &d.due, &d.now, &d.retryFrom, &d.heldAt)
	})
	if queryErr != nil {
		t.Fatal(queryErr)
	}
	anchors := readinessAnchorsFor(r)
	anchors.mu.Lock()
	defer anchors.mu.Unlock()
	for _, d := range due {
		asked := r.clock.Now()
		if d.due != nil {
			from, ok := anchors.rows[d.number]
			if !ok {
				from = readinessAnchor{d.now, r.clock.Now()}
				if stored, persisted := d.persisted(anchors.since); persisted && !readinessAnchorsHeard {
					from.stored = stored
				}
			}
			asked = from.at.Add(d.due.Sub(from.stored))
		}
		if next.IsZero() || asked.Before(next) {
			next = asked
		}
	}
	return next, err
}

type readinessDueRow struct {
	number         int
	due, retryFrom *time.Time
	heldAt         *time.Time
	now            time.Time
}

// persisted is the database time at which the repair last stored the wait of d's pull request, the
// time the readiness-asked hook reports in a testhooks build: the start of its missing-answer hold
// (head_repair_held_at), or the time its retry counts from (retry_from). Only a wait stored after
// since, the last shift of the test's times, counts: the test clock stood at its present time then.
// Without the hook, a deadline counted from the later query's time would lose the time the
// database took since, where the repair's own clock stood still.
func (d readinessDueRow) persisted(since time.Time) (time.Time, bool) {
	var stored time.Time
	for _, at := range []*time.Time{d.heldAt, d.retryFrom} {
		if at != nil && !at.Before(since) && !at.After(d.now) && at.After(stored) {
			stored = *at
		}
	}
	return stored, !stored.IsZero()
}

func readinessDatabaseTime(t *testing.T, r *WindowReconcile, at time.Time) time.Time {
	t.Helper()
	now, err := r.windowClock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return now.Add(at.Sub(r.clock.Now()))
}

func readinessPassTime(t *testing.T, r *WindowReconcile, clk *clocktest.Fake, d time.Duration) {
	t.Helper()
	clk.Advance(d)
	if !readinessShiftTimes(t, r, d) {
		t.FailNow()
	}
}

func readinessShiftTimes(t *testing.T, r *WindowReconcile, d time.Duration) bool {
	t.Helper()
	var since time.Time
	if err := r.pool.QueryRow(t.Context(), `
		with heads as (
			update pull_request_heads set checked_at = checked_at - $1::interval, event_at = event_at - $1::interval
			where lower(repo) = 'acme/widgets'
		), fences as (
			update merge_window_readiness_policy_fences set recorded_at = recorded_at - $1::interval
			where repo = 'acme/widgets'
		), repositories as (
			update merge_window_repositories set
				github_readiness_complete_at = github_readiness_complete_at - $1::interval,
				github_readiness_empty_at = github_readiness_empty_at - $1::interval,
				read_at = read_at - $1::interval, base_moved_at = base_moved_at - $1::interval
			where repo = 'acme/widgets'
		), tips as (
			update workflow_task_readiness_base_tips set observed_at = observed_at - $1::interval
			where repo = 'acme/widgets'
		), facts as (
			update pull_request_window_facts set
			github_readiness = case when github_readiness ? 'read_at' then jsonb_set(github_readiness, '{read_at}',
				to_jsonb((github_readiness->>'read_at')::timestamptz - $1::interval)) else github_readiness end,
			github_readiness_fence = github_readiness_fence
				|| case when github_readiness_fence ? 'retry_at' then jsonb_build_object('retry_at',
					(github_readiness_fence->>'retry_at')::timestamptz - $1::interval) else '{}'::jsonb end
				|| case when github_readiness_fence ? 'retry_from' then jsonb_build_object('retry_from',
					(github_readiness_fence->>'retry_from')::timestamptz - $1::interval) else '{}'::jsonb end
				|| case when github_readiness_fence ? 'head_repair_at' then jsonb_build_object('head_repair_at',
					(github_readiness_fence->>'head_repair_at')::timestamptz - $1::interval) else '{}'::jsonb end
				|| case when github_readiness_fence ? 'head_repair_held_at' then jsonb_build_object('head_repair_held_at',
					(github_readiness_fence->>'head_repair_held_at')::timestamptz - $1::interval) else '{}'::jsonb end,
			github_readiness_invalidated_at = github_readiness_invalidated_at - $1::interval
			where repo = 'acme/widgets'
		)
		select clock_timestamp()`, d).Scan(&since); err != nil {
		t.Error(err)
		return false
	}
	anchors := readinessAnchorsFor(r)
	anchors.mu.Lock()
	defer anchors.mu.Unlock()
	anchors.since = since
	for number, a := range anchors.rows {
		a.stored = a.stored.Add(-d)
		anchors.rows[number] = a
	}
	return true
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
	next, _ := readinessRefresh(ctx, t, r)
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
		readinessPassTime(t, r, clk, next.Sub(clk.Now()))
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
		readinessPassTime(t, r, clk, due.Sub(clk.Now()))
		reads := readinessReadsOfSeven(fake)
		next, _ := readinessRefresh(ctx, t, r)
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
	readinessPassTime(t, r, clk, due.Add(-time.Second).Sub(clk.Now()))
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
		readinessDatabaseTime(t, r, now), readinessDatabaseTime(t, r, asked))
	if err != nil || tag.RowsAffected() != 2 {
		t.Fatalf("setup: owe #7 a retry now and #8 one at %v: %v (%d open rows)", asked, err, tag.RowsAffected())
	}
	fake.mu.Lock()
	fake.readinessRuleTime = func(string) {
		clk.Set(clk.Now().Add(30 * time.Second))
		readinessShiftTimes(t, r, 30*time.Second)
	}
	fake.mu.Unlock()
	reads := readinessReadsOfSeven(fake)
	next, _ := readinessRefresh(ctx, t, r)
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
	next, err := readinessRefresh(ctx, t, r)
	if readinessReadsOfSeven(fake) == reads {
		t.Fatalf("setup: the repair at %v did not ask GitHub for #7, owed by the wake", before)
	}
	if next.IsZero() || next.After(before.Add(windowReadinessRetryAfter)) {
		t.Fatalf("after a read of #7 that GitHub did not answer (%v) the repair asked to run again at %v; want by %v", err, next, before.Add(windowReadinessRetryAfter))
	}
}

// A read the readiness repair owes that GitHub's batch leaves unanswered is asked for again a minute
// after the batch ends, as where the repair asks to run again once it has read the batch.
//
// Fails where the minute counts from the start of the read: a batch that takes a while brings the
// next read of the unanswered pull request closer by as long as it took.
func TestReadinessRepairAsksAgainAMinuteAfterTheUnansweredBatchEnds(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(windowTestStart)
	r, fake := newReadinessTestReconcileWithClock(t, censusPacingClock{clk})
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
	primeReadiness(t, r)
	deliverRulesetWake(t, r)
	settleRulesetWake(t, r)
	fake.mu.Lock()
	fake.omitDirect = map[int]bool{7: true}
	fake.beforeDirect = func() {
		clk.Advance(20 * time.Second)
		readinessShiftTimes(t, r, 20*time.Second)
	}
	fake.mu.Unlock()
	reads := readinessReadsOfSeven(fake)
	next, err := readinessRefresh(t.Context(), t, r)
	if readinessReadsOfSeven(fake) == reads {
		t.Fatal("setup: the repair did not ask GitHub for #7, owed by the wake")
	}
	if want := clk.Now().Add(windowReadinessRetryAfter); next.Before(want) {
		t.Fatalf("after a batch that ended at %v without #7's answer (%v) the repair asked to run again at %v; want no sooner than %v",
			clk.Now(), err, next, want)
	}
}

func readinessConflictAsked(t *testing.T, r *WindowReconcile, clk *clocktest.Fake) time.Duration {
	t.Helper()
	next, err := readinessRefresh(t.Context(), t, r)
	if err != nil {
		t.Fatal(err)
	}
	if next.IsZero() {
		return 0
	}
	return next.Sub(clk.Now())
}

// GitHub computes a conflict result only once it is asked, and answers UNKNOWN until then. A sweep
// that gets UNKNOWN covers the pull request, so the repository's clock moves, and the readiness
// repair asks again a few seconds later with no event to come. The answer ends the questions.
//
// Fails where a pending answer asks for no later read (Retry): the pull request stays without an
// answer until the next sweep.
func TestReadinessRepairAsksAgainForAConflictResultGitHubHadNotComputed(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{"MERGEABLE", "CONFLICTING"} {
		t.Run(answer, func(t *testing.T) {
			t.Parallel()
			clk := clocktest.New(windowTestStart)
			r, fake := newReadinessTestReconcileWithClock(t, clk)
			pull := readinessTestPull("UNKNOWN", "base")
			fake.pulls = []map[string]any{pull}
			primeReadiness(t, r)
			var complete bool
			if err := r.pool.QueryRow(t.Context(), `select github_readiness_complete_at is not null from merge_window_repositories
				where repo = 'acme/widgets'`).Scan(&complete); err != nil || !complete {
				t.Fatalf("an UNKNOWN conflict result kept the sweep incomplete: %t, %v", complete, err)
			}
			reads := readinessReadsOfSeven(fake)
			wait := readinessConflictAsked(t, r, clk)
			if wait <= 0 || wait > 5*time.Second || readinessReadsOfSeven(fake) != reads {
				t.Fatalf("after a sweep that got UNKNOWN the repair asks again in %v, with %d reads at once; want within 5s and none at once",
					wait, readinessReadsOfSeven(fake)-reads)
			}
			fake.mu.Lock()
			maps.Copy(pull, readinessTestPull(answer, "base"))
			fake.mu.Unlock()
			readinessPassTime(t, r, clk, wait)
			if again := readinessConflictAsked(t, r, clk); again != 0 {
				t.Errorf("after GitHub's answer the repair asks again in %v, want never", again)
			}
			if got := readGitHubReadinessTest(t, r)["conflict"]; got != answer {
				t.Fatalf("the second question stored the conflict result %v, want %s", got, answer)
			}
			reads = readinessReadsOfSeven(fake)
			readinessPassTime(t, r, clk, time.Hour)
			if readinessConflictAsked(t, r, clk); readinessReadsOfSeven(fake) != reads {
				t.Fatal("a later run of the repair read an answered pull request again")
			}
		})
	}
}

// A conflict result that never comes is asked for later each time, at least at the sweep's own
// interval, and a new base starts the waits again, since GitHub drops its answer there.
func TestReadinessRepairAsksLaterEachTimeForAConflictResultThatNeverComes(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(windowTestStart)
	r, fake := newReadinessTestReconcileWithClock(t, clk)
	pull := readinessTestPull("UNKNOWN", "base")
	fake.pulls = []map[string]any{pull}
	primeReadiness(t, r)
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 160 * time.Second,
		5 * time.Minute, 5 * time.Minute}
	var waits []time.Duration
	for range want {
		wait := readinessConflictAsked(t, r, clk)
		waits = append(waits, wait)
		readinessPassTime(t, r, clk, wait)
	}
	if !slices.Equal(waits, want) {
		t.Fatalf("the repair asks again after %v; want %v", waits, want)
	}
	fake.mu.Lock()
	fake.base = "base-2"
	pull["baseRef"] = map[string]any{"target": map[string]any{"oid": "base-2"}}
	fake.mu.Unlock()
	if wait := readinessConflictAsked(t, r, clk); wait != want[0] {
		t.Fatalf("after a read at a new base the repair asks again in %v, want %v", wait, want[0])
	}
}

// A pull request that GitHub's other answers keep out needs no conflict result, so an UNKNOWN there
// asks for no later read.
func TestReadinessRepairAsksNoConflictResultOfAPullRequestThatCannotLand(t *testing.T) {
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
			pull := readinessTestPull("UNKNOWN", "base")
			change(pull)
			fake.pulls = []map[string]any{pull}
			primeReadiness(t, r)
			reads := readinessReadsOfSeven(fake)
			if wait := readinessConflictAsked(t, r, clk); wait != 0 || readinessReadsOfSeven(fake) != reads {
				t.Fatalf("the repair asks again in %v after %d reads, want no question", wait, readinessReadsOfSeven(fake)-reads)
			}
		})
	}
}

// The readiness repair can run in another process than the sweep, and sleeps with no end while
// nothing is owed, so a sweep that got UNKNOWN wakes it. A sweep that got every answer wakes nobody.
func TestReadinessSweepWakesTheRepairForAConflictResultGitHubHadNotComputed(t *testing.T) {
	t.Parallel()
	for mergeable, wakes := range map[string]bool{"UNKNOWN": true, "MERGEABLE": false} {
		t.Run(mergeable, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			fake.pulls = []map[string]any{readinessTestPull(mergeable, "base")}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			conn := listenConn(t, ctx, r.pool, MergeWindowRefreshChannel)
			if err := r.sweepGitHubReadiness(ctx); err != nil {
				t.Fatal(err)
			}
			got := notifiedBeforeMarker(t, ctx, r.pool, conn, MergeWindowRefreshChannel)
			if (got != nil) != wakes || got != nil && got.Payload != "" {
				t.Fatalf("a sweep that got %s notified %+v, want a wake of the repair: %t", mergeable, got, wakes)
			}
		})
	}
}

// The readiness repair runs again at the time its own read asked for (readinessRetryAt), so that
// read wakes nobody. A wake would run the repair again after windowWakeGap, and a pull request that
// stays due after the repair's read whatever time it asked for, as one that GitHub answers with no
// target branch, would be read every 2 seconds.
//
// Fails where each write of a read that owes the repair a read wakes the repair, the repair's own
// writes included.
func TestTheReadinessRepairsOwnReadWakesNobody(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	clk := clocktest.New(windowTestStart)
	r, fake := newReadinessTestReconcileWithClock(t, clk)
	fake.pulls = []map[string]any{readinessTestPull("UNKNOWN", "base")}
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
	s, err := NewAttributor().LoadEveryWindowSnapshot(ctx, r.pool, "acme/widgets", windowSnapshotNow(t, ctx, r.pool))
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 7 })
	if i < 0 {
		t.Fatalf("the snapshot holds no #7: %+v", s.PullRequests)
	}
	return s.PullRequests[i], mergewindow.GitHubAdmission(s.PullRequests[i], s.BaseSHA, s.Producer, mergewindow.BranchRulesAdmission)
}

// GitHub drops its conflict results at each push to the default branch. The last one still counts,
// with the checks of its test merge, until a newer read replaces it, so a push takes no judged pull
// request out. A member of a staging that passed is about to land: it counts only at the head it
// lands on, so the push leaves it unread and the repair reads it there at once.
func TestAPushToTheDefaultBranchKeepsTheLastConflictResultOutsideALanding(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	pull := readinessTestPull("MERGEABLE", "base")
	pull["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 1)
	fake.pulls = []map[string]any{pull}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
	primeReadiness(t, r)
	if _, got := readinessSnapshotOfSeven(t, ctx, r); !got.Ready {
		t.Fatalf("setup: #7 is not ready before the push: %+v", got)
	}
	in := &Intake{pool: r.pool, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
		heldDurable: heldDurable{tuning: tuningFor(t)}}
	fake.mu.Lock()
	fake.base = "base-2"
	maps.Copy(pull, readinessTestPull("CONFLICTING", "base-2"))
	pull["baseRef"] = map[string]any{"target": map[string]any{"oid": "base-2"}}
	fake.mu.Unlock()
	if _, err := in.route(ctx, nil, windowBodyEnvelope(t, "base-push", "push.branch.main", "push", windowPushBody("base", "base-2", "unrelated.txt"))); err != nil {
		t.Fatal(err)
	}
	reads := readinessReadsOfSeven(fake)
	if _, err := r.refreshGitHubReadiness(ctx); err != nil || readinessReadsOfSeven(fake) != reads {
		t.Fatalf("a push to the default branch owed a read of #7 outside a landing: %d reads, %v", readinessReadsOfSeven(fake)-reads, err)
	}
	if p, got := readinessSnapshotOfSeven(t, ctx, r); !p.ReadinessBeforePush || !got.Ready {
		t.Fatalf("after the push #7 = %+v with its earlier read counted: %t; want it ready as before", got, p.ReadinessBeforePush)
	}
	if _, err := r.pool.Exec(ctx, `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits)
		values ('acme/widgets', gen_random_uuid(), gen_random_uuid(), 'base-2', '[{"number":7,"head":"head-7"}]', '[]')`); err != nil {
		t.Fatal(err)
	}
	if _, got := readinessSnapshotOfSeven(t, ctx, r); !got.Ready {
		t.Fatalf("a staging that still runs took #7's last answer away: %+v", got)
	}
	if _, err := r.pool.Exec(ctx, `update merge_bot_stagings set verdict = 'passed' where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	if p, got := readinessSnapshotOfSeven(t, ctx, r); p.ReadinessBeforePush || got.Ready || got.Fact != mergewindow.UnreadState {
		t.Fatalf("a landing's member counts its read of the earlier base: %+v, %t", got, p.ReadinessBeforePush)
	}
	if _, err := r.refreshGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	if p, got := readinessSnapshotOfSeven(t, ctx, r); got.Ready || got.Unread != "" || p.GitHubReadiness.Conflict != "CONFLICTING" {
		t.Fatalf("the repair's read at the new base did not replace the last answer: %+v, %+v", got, p.GitHubReadiness)
	}
}

// GitHub can answer MERGEABLE with a test merge of the head on an older commit of the default
// branch: where the branch moves faster than GitHub computes test merges, the merge it shows lags
// the branch for hours. Where GitHub's comparison places that commit in the history of the tip the
// read saw, the answer is GitHub's conflict result there, as a read there would have stored it, so
// the window counts it outside a landing as it counts its last answer after a push. A landing's
// member counts only a read at the tip it saw, also where Dispatch's own record of the tip is still
// that older commit. A test merge of another head, or on a commit outside the default branch's
// history (a branch that a retargeted pull request left, or a rewritten branch), answers nothing.
//
// Fails where a read keeps a MERGEABLE answer only at the commit it read as the branch's tip: each
// read that the default branch outran stores no conflict result, and no pull request is ready.
func TestAReadThatGetsATestMergeOfAnOlderBaseKeepsGitHubsConflictResultThere(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ baseRefOID, head, inMain string }{
		// #21295 on 2027-01-01: baseRefOid and the test merge name the same older commit.
		"base_of_the_pull_request": {baseRefOID: "older-base", head: "head-7"},
		// #21012 on 2027-01-01: the test merge is newer than baseRefOid and older than the tip.
		"between_base_and_tip": {baseRefOID: "oldest-base", head: "head-7"},
		"another_head":         {baseRefOID: "oldest-base", head: "previous-head"},
		"outside_the_branch":   {baseRefOID: "oldest-base", head: "head-7", inMain: "diverged"},
		"newer_than_the_tip":   {baseRefOID: "oldest-base", head: "head-7", inMain: "ahead"},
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
			if c.inMain != "" {
				fake.comparisonOf = map[string]string{"base...older-base": c.inMain}
			}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			// A test merge that answers nothing leaves the read uncovered, so that sweep is incomplete.
			swept := r.sweepGitHubReadiness(ctx)
			p, got := readinessSnapshotOfSeven(t, ctx, r)
			if c.head != "head-7" || c.inMain != "" {
				if got.Ready || p.GitHubReadiness == nil || p.GitHubReadiness.Conflict != "UNKNOWN" || p.GitHubReadiness.MergeCommit != "" ||
					p.GitHubReadiness.Base != "base" || p.GitHubReadiness.BaseBehindRead || swept == nil {
					t.Fatalf("a test merge that answers nothing counted for #7 (sweep %v): %+v, %+v", swept, got, p.GitHubReadiness)
				}
				return
			}
			if o := p.GitHubReadiness; o == nil || o.Conflict != "MERGEABLE" || o.Base != "older-base" || !o.BaseBehindRead ||
				o.MergeCommit != "test-merge" || o.MergeChecks == nil || o.MergeabilityPending {
				t.Fatalf("the read did not keep GitHub's conflict result at the test merge's base: %+v", o)
			}
			fake.mu.Lock()
			compared := slices.Contains(fake.comparisons, "base...older-base")
			fake.mu.Unlock()
			if !compared {
				t.Fatal("the read kept the older test merge without asking GitHub whether its base is in the default branch")
			}
			if swept != nil {
				t.Fatalf("the sweep that kept #7's answer is incomplete: %v", swept)
			}
			if !p.ReadinessBeforePush || !got.Ready {
				t.Fatalf("#7 = %+v with its answer at an older base counted: %t; want it ready", got, p.ReadinessBeforePush)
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
			if _, got := readinessSnapshotOfSeven(t, ctx, r); got.Ready || got.Fact != mergewindow.UnreadState {
				t.Fatalf("a landing's member counts a test merge of an older base: %+v", got)
			}
			// Dispatch's record of the tip can lag the tip that the read saw: the landing's member
			// still counts only a read at the tip it saw.
			if _, err := r.pool.Exec(ctx, `update merge_window_repositories set base_sha = 'older-base' where repo = 'acme/widgets'`); err != nil {
				t.Fatal(err)
			}
			if p, got := readinessSnapshotOfSeven(t, ctx, r); got.Ready || got.Fact != mergewindow.UnreadState || p.ReadinessBeforePush {
				t.Fatalf("a landing's member counts a test merge on the commit Dispatch still takes for the tip: %+v", got)
			}
			reads := readinessReadsOfSeven(fake)
			if _, err := r.refreshGitHubReadiness(ctx); err != nil || readinessReadsOfSeven(fake) == reads {
				t.Fatalf("the repair did not read the landing's member again: %d reads, %v", readinessReadsOfSeven(fake)-reads, err)
			}
		})
	}
}

// Another base branch than the default one counts only a read at its tip, so there a test merge of
// an older commit stays a pending conflict result.
func TestATestMergeOfAnOlderCommitOfAnotherBaseBranchStaysPending(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	pull := readinessTestPull("MERGEABLE", "older-base")
	pull["baseRefName"], pull["baseRefOid"] = "release", "older-base"
	fake.pulls = []map[string]any{pull}
	primeReadiness(t, r)
	if got := readGitHubReadinessTest(t, r); got["conflict"] != "UNKNOWN" || got["mergeability_pending"] != true ||
		got["base"] != "base" || got["merge_commit"] != nil {
		t.Fatalf("a test merge of an older commit of release counted as a conflict result: %v", got)
	}
}
