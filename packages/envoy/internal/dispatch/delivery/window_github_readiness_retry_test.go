package delivery

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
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

// A conflict result that never comes is asked for later each time, at least at the sweep's own
// interval, and a new base starts the waits again, since GitHub drops its answer there.
func TestReadinessRepairAsksLaterEachTimeForAConflictResultThatNeverComes(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(windowTestStart)
	r, fake := newReadinessTestReconcileWithClock(t, clk)
	pull := readinessTestPull("UNKNOWN", "base")
	fake.pulls = []map[string]any{pull}
	primeReadiness(t, r)
	waits := []time.Duration{readinessConflictAsked(t, r, clk)}
	for range 8 {
		clk.Advance(waits[len(waits)-1])
		waits = append(waits, readinessConflictAsked(t, r, clk))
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
	fake.mu.Unlock()
	clk.Advance(waits[len(waits)-1])
	if wait := readinessConflictAsked(t, r, clk); wait <= 0 || wait > 5*time.Second {
		t.Fatalf("after a read at a new base the repair asks again in %v, want within 5s", wait)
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
			if (got != nil) != wakes || got != nil && got.Payload != "acme/widgets" {
				t.Fatalf("a sweep that got %s notified %+v, want a wake of the repair: %t", mergeable, got, wakes)
			}
		})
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

// The two kinds of wait share no count: a pull request whose conflict result GitHub left open for
// many reads, and whose next read stays uncovered, is read again as after a first uncovered read.
func TestReadinessRepairCountsUncoveredReadsApartFromConflictQuestions(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(windowTestStart)
	r, fake := newReadinessTestReconcileWithClock(t, clk)
	fake.pulls = []map[string]any{readinessTestPull("UNKNOWN", "base")}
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

func primeReadinessOf(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, first, count int) {
	t.Helper()
	fake.pulls = nil
	for n := first; n < first+count; n++ {
		seedWindowHead(t, t.Context(), r.pool, "acme/widgets", n, "main")
		head := fmt.Sprintf("head-%d", n)
		p := readinessTestPull("MERGEABLE", "base")
		p["number"], p["headRefOid"], p["headRefName"] = n, head, fmt.Sprintf("branch-%d", n)
		p["potentialMergeCommit"] = map[string]any{"oid": "test-merge-" + head, "statusCheckRollup": nil,
			"parents": map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": head}}}}
		fake.pulls = append(fake.pulls, p)
	}
	primeReadiness(t, r)
}

// One batch that GitHub fails leaves the pull requests of the others with their answers, in a run of
// the repair and in a sweep. The sweep still fails, so it moves no coverage.
func TestReadinessReadsTheOtherBatchesAfterOneFails(t *testing.T) {
	t.Parallel()
	const first, pulls = 7, windowReadinessCheckBatch + 5
	for name, read := range map[string]func(*WindowReconcile, context.Context) error{
		"repair": func(r *WindowReconcile, ctx context.Context) error {
			_, err := r.refreshGitHubReadiness(ctx)
			return err
		},
		"sweep": (*WindowReconcile).sweepGitHubReadiness,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			clk := clocktest.New(windowTestStart)
			r, fake := newReadinessTestReconcileWithClock(t, clk)
			primeReadinessOf(t, r, fake, first, pulls)
			coverage := readinessCoverage(t, r)
			var before time.Time
			if err := r.pool.QueryRow(ctx, `update pull_request_window_facts set github_readiness_invalidated_at = clock_timestamp()
				where repo = 'acme/widgets' and number >= $1 returning clock_timestamp()`, first).Scan(&before); err != nil {
				t.Fatal(err)
			}
			fake.mu.Lock()
			fake.refuseBatchOf = first
			fake.mu.Unlock()
			if err := read(r, ctx); err == nil {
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
		})
	}
}

// A sweep that a later step ends still names each batch that GitHub failed before that step.
func TestReadinessSweepNamesAFailedBatchWhenALaterStepFails(t *testing.T) {
	t.Parallel()
	const first = 7
	r, fake := newReadinessTestReconcile(t)
	primeReadinessOf(t, r, fake, first, windowReadinessCheckBatch+5)
	lists := 0
	fake.mu.Lock()
	fake.pullsPerPage, fake.refuseBatchOf = windowReadinessCheckBatch, first
	fake.reply = func(w http.ResponseWriter, _, query string) bool {
		if !strings.Contains(query, "pullRequests(states:OPEN") {
			return false
		}
		lists++
		if lists == 1 {
			return false
		}
		mustEncode(t, w, map[string]any{"data": nil, "errors": []any{map[string]any{"type": "INTERNAL", "message": "the second page was not read"}}})
		return true
	}
	fake.mu.Unlock()
	err := r.sweepGitHubReadiness(t.Context())
	if err == nil || !strings.Contains(err.Error(), "the second page was not read") {
		t.Fatalf("setup: the second page did not end the sweep: %v", err)
	}
	if !strings.Contains(err.Error(), "read the readiness of [7 8 ") {
		t.Fatalf("the sweep does not name the batch that failed before its second page: %v", err)
	}
}

// The first sweep that covers a repository takes the answers from an earlier read away from the pull
// requests it did not cover, and with them the last conflict result and the time of its first UNKNOWN.
func TestTheFirstCoverageDropsTheKeptConflictResultOfAnUncoveredPullRequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	primeReadiness(t, r)
	if tag, err := r.pool.Exec(ctx, `update pull_request_window_facts set github_readiness = github_readiness || jsonb_build_object(
			'last_conflict', jsonb_build_object('conflict', 'MERGEABLE', 'merge_checks', null),
			'unknown_since', github_readiness->'read_at', 'conflict_unanswered', true)
		where repo = 'acme/widgets' and number = 7`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("setup: keep a conflict result for #7: %d rows, %v", tag.RowsAffected(), err)
	}
	clearReadinessCoverage(t, r)
	fake.mu.Lock()
	fake.omitDirect = map[int]bool{7: true}
	fake.mu.Unlock()
	if err := r.sweepGitHubReadiness(ctx); err == nil {
		t.Fatal("setup: a sweep that GitHub gave no answer for #7 reported no error")
	}
	if readinessCoverage(t, r) == nil {
		t.Fatal("setup: the sweep did not cover the repository for the first time")
	}
	stored := readGitHubReadinessTest(t, r)
	for _, field := range []string{"last_conflict", "unknown_since", "conflict_unanswered"} {
		if stored[field] != nil {
			t.Errorf("#7 keeps %s = %v from before the first coverage", field, stored[field])
		}
	}
	if stored["conflict"] != "UNKNOWN" || stored["review"] != "" {
		t.Errorf("setup: the first coverage did not take #7's answers away: %v", stored)
	}
}

// GitHub drops its conflict result and answers UNKNOWN while it computes the next one. Outside a
// landing the last result at the same head and target branch counts until then, over any number of
// such reads and an invalidation between them; the stored observation still says UNKNOWN. A member of
// a staging that passed has no such result.
func TestTheLastConflictResultCountsWhileGitHubComputesTheNext(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	pull := readinessTestPull("MERGEABLE", "base")
	pull["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 1)
	fake.pulls = []map[string]any{pull}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
	primeReadiness(t, r)
	in := &Intake{pool: r.pool, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
		heldDurable: heldDurable{tuning: tuningFor(t)}}
	fake.mu.Lock()
	fake.base = "base-2"
	maps.Copy(pull, readinessTestPull("UNKNOWN", "base-2"))
	pull["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 1)
	pull["baseRef"] = map[string]any{"target": map[string]any{"oid": "base-2"}}
	pull["potentialMergeCommit"] = nil
	fake.mu.Unlock()
	if _, err := in.route(ctx, nil, windowBodyEnvelope(t, "base-push", "push.branch.main", "push", windowPushBody("base", "base-2", "unrelated.txt"))); err != nil {
		t.Fatal(err)
	}
	counts := func(when string) {
		t.Helper()
		if err := r.sweepGitHubReadiness(ctx); err != nil {
			t.Fatal(err)
		}
		if stored := readGitHubReadinessTest(t, r); stored["conflict"] != "UNKNOWN" || stored["base"] != "base-2" || stored["merge_checks"] != nil {
			t.Fatalf("%s: the stored observation is %v, want GitHub's UNKNOWN at base-2", when, stored)
		}
		if p, got := readinessSnapshotOfSeven(t, ctx, r); !got.Ready || p.GitHubReadiness.Conflict != mergewindow.MergeableYes {
			t.Fatalf("%s: #7 = %+v on %+v, want it ready on the last result", when, got, p.GitHubReadiness)
		}
	}
	counts("the first UNKNOWN after a push")
	counts("the second UNKNOWN")
	if _, err := in.route(ctx, nil, windowBodyEnvelope(t, "out-of-order", "push.branch.main", "push", windowPushBody("base-0", "base-1", "unrelated.txt"))); err != nil {
		t.Fatal(err)
	}
	counts("an UNKNOWN after a push that came out of order")
	if _, err := r.pool.Exec(ctx, `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, verdict)
		values ('acme/widgets', gen_random_uuid(), gen_random_uuid(), 'base-2', '[{"number":7,"head":"head-7"}]', '[]', 'passed')`); err != nil {
		t.Fatal(err)
	}
	if p, got := readinessSnapshotOfSeven(t, ctx, r); got.Ready || got.Fact != mergewindow.UnreadMergeability || p.GitHubReadiness.Conflict != "UNKNOWN" {
		t.Fatalf("a landing's member counts an earlier conflict result: %+v on %+v", got, p.GitHubReadiness)
	}
	fake.mu.Lock()
	maps.Copy(pull, readinessTestPull("CONFLICTING", "base-2"))
	pull["baseRef"] = map[string]any{"target": map[string]any{"oid": "base-2"}}
	fake.mu.Unlock()
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	if stored := readGitHubReadinessTest(t, r); stored["conflict"] != "CONFLICTING" || stored["last_conflict"] != nil {
		t.Fatalf("GitHub's answer did not replace the last result: %v", stored)
	}
}

// The last conflict result counts for ConflictAnswerLimit from the first read that got UNKNOWN,
// however many such reads and pushes to the default branch fall in that time. After it #7 is unread,
// as with no earlier result, until GitHub answers. An event that drops the result starts no time.
func TestTheLastConflictResultEndsWhereGitHubGivesNoNewOne(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	pull := readinessTestPull("MERGEABLE", "base")
	pull["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 1)
	fake.pulls = []map[string]any{pull}
	fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
	primeReadiness(t, r)
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
		heldDurable: heldDurable{tuning: tuningFor(t)}}
	answer := func(mergeable, base string) {
		t.Helper()
		fake.mu.Lock()
		defer fake.mu.Unlock()
		fake.base = base
		maps.Copy(pull, readinessTestPull(mergeable, base))
		pull["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 1)
		pull["baseRef"] = map[string]any{"target": map[string]any{"oid": base}}
		if mergeable == "UNKNOWN" {
			pull["potentialMergeCommit"] = nil
		}
	}
	push := func(before, after string) {
		t.Helper()
		answer("UNKNOWN", after)
		if _, err := in.route(ctx, nil, windowBodyEnvelope(t, "push-"+after, "push.branch.main", "push", windowPushBody(before, after, "unrelated.txt"))); err != nil {
			t.Fatal(err)
		}
	}
	sweep := func(when string, ready bool) map[string]any {
		t.Helper()
		if err := r.sweepGitHubReadiness(ctx); err != nil {
			t.Fatal(err)
		}
		if _, got := readinessSnapshotOfSeven(t, ctx, r); got.Ready != ready || !ready && got.Fact != mergewindow.UnreadMergeability {
			t.Fatalf("%s: #7 = %+v, want ready=%t, else its conflict result unread", when, got, ready)
		}
		return readGitHubReadinessTest(t, r)
	}
	age := func(by time.Duration) {
		t.Helper()
		if tag, err := r.pool.Exec(ctx, `update pull_request_window_facts set github_readiness = jsonb_set(github_readiness, '{unknown_since}',
			to_jsonb((github_readiness->>'unknown_since')::timestamptz - $1::float8 * interval '1 second'))
			where repo = 'acme/widgets' and number = 7 and github_readiness ? 'unknown_since'`, by.Seconds()); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("setup: #7 has no time of its first UNKNOWN: %d rows, %v", tag.RowsAffected(), err)
		}
	}

	push("base", "base-2")
	if stored := readGitHubReadinessTest(t, r); stored["unknown_since"] != nil {
		t.Fatalf("a push started the time with no read of GitHub: %v", stored)
	}
	first := sweep("the first UNKNOWN", true)["unknown_since"]
	for range 9 {
		sweep("one of many UNKNOWN in a short time", true)
	}
	push("base-2", "base-3")
	if again := sweep("an UNKNOWN at the next base", true)["unknown_since"]; first == nil || again != first {
		t.Fatalf("a push to the default branch moved the first UNKNOWN from %v to %v", first, again)
	}
	age(mergewindow.ConflictAnswerLimit - time.Minute)
	sweep("an UNKNOWN before the limit", true)
	age(time.Minute)
	if stored := sweep("an UNKNOWN after the limit", false); stored["last_conflict"] != nil || stored["conflict_unanswered"] != true {
		t.Fatalf("the last result was not dropped after the limit: %v", stored)
	}
	push("base-3", "base-4")
	sweep("an UNKNOWN at a base after the limit", false)
	answer("MERGEABLE", "base-4")
	if stored := sweep("GitHub's answer", true); stored["unknown_since"] != nil || stored["conflict_unanswered"] != nil {
		t.Fatalf("GitHub's answer did not end the time: %v", stored)
	}
	push("base-4", "base-5")
	sweep("an UNKNOWN after that answer", true)

	answer("MERGEABLE", "base-5")
	sweep("GitHub's second answer", true)
	if tag, err := r.pool.Exec(ctx, `update pull_request_window_facts set github_readiness = jsonb_set(github_readiness, '{read_at}',
		to_jsonb((github_readiness->>'read_at')::timestamptz - $1::float8 * interval '1 second'))
		where repo = 'acme/widgets' and number = 7`, mergewindow.ConflictAnswerLimit.Seconds()); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("setup: age the second answer: %d rows, %v", tag.RowsAffected(), err)
	}
	if _, err := in.route(ctx, nil, windowBodyEnvelope(t, "edited", "pr.7", "pull_request",
		windowPullRequestBody("edited", 7, "head-7", "2026-09-03T12:03:00Z", 1, 2, 1))); err != nil {
		t.Fatal(err)
	}
	if stored := readGitHubReadinessTest(t, r); stored["last_conflict"] == nil || stored["unknown_since"] != nil {
		t.Fatalf("an edit must drop the old answer, keep it as the last one and start no time: %v", stored)
	}
	answer("UNKNOWN", "base-5")
	sweep("the first UNKNOWN after an edit dropped an old answer", true)
}

// A landing's member is read again after windowWakeGap while GitHub computes its conflict result, but
// not where GitHub fails the batch: the run asks again after windowReadinessRetryAfter.
func TestALandingsBatchThatGitHubFailsIsNotReadAgainAtOnce(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		refuse int
		want   time.Duration
	}{
		"GitHub answers UNKNOWN": {0, windowWakeGap},
		"GitHub fails the batch": {7, windowReadinessRetryAfter},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clk := clocktest.New(windowTestStart)
			r, fake := newReadinessTestReconcileWithClock(t, clk)
			fake.pulls = []map[string]any{readinessTestPull("UNKNOWN", "base")}
			fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
			primeReadiness(t, r)
			if _, err := r.pool.Exec(t.Context(), `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, verdict)
				values ('acme/widgets', gen_random_uuid(), gen_random_uuid(), 'base', '[{"number":7,"head":"head-7"}]', '[]', 'passed')`); err != nil {
				t.Fatal(err)
			}
			clk.Advance(windowConflictRetry.Base)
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
