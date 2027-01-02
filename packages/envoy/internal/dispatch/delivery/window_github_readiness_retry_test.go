package delivery

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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

// TestAHeadWriteThatOpensAPullRequestTheSweepLeftOwedWakesTheRepair: the sweep reads #7 of
// acme/widgets while Dispatch holds no open head of it, either no head at all or a closed one, and
// GitHub has not yet computed its conflict result, so the read owes the repair another read
// (Retry). The repair reads only open pull requests, so it reads nothing and asks for no later run.
// The head write that then records #7 as open wakes the repair. A second write of that open head,
// and the first open head of a pull request whose read owes nothing, wake nobody.
//
// Fails where a head write that opens a pull request wakes no repair, which leaves #7 without a
// conflict result until the next sweep.
func TestAHeadWriteThatOpensAPullRequestTheSweepLeftOwedWakesTheRepair(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, mergeable, held string
		owed                  bool
	}{
		{"no head", "UNKNOWN", `delete from pull_request_heads where repo = 'acme/widgets' and number = 7`, true},
		{"closed head", "UNKNOWN", `update pull_request_heads set state = 'closed' where repo = 'acme/widgets' and number = 7`, true},
		{"nothing owed", "MERGEABLE", `delete from pull_request_heads where repo = 'acme/widgets' and number = 7`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			fake.pulls = []map[string]any{readinessTestPull(tc.mergeable, "base")}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			if tag, err := r.pool.Exec(ctx, tc.held); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("setup: leave #7 with no open head: %v, %d rows", err, tag.RowsAffected())
			}
			if err := r.sweepGitHubReadiness(ctx); err != nil {
				t.Fatal(err)
			}
			if owed := readinessRetryOwed(t, r, "acme/widgets", 7); owed != tc.owed {
				t.Fatalf("setup: the sweep's read of %s owes the repair a read: %t, want %t", tc.mergeable, owed, tc.owed)
			}
			reads := readinessReadsOfSeven(fake)
			if next, err := r.refreshGitHubReadiness(ctx); err != nil || !next.IsZero() || readinessReadsOfSeven(fake) != reads {
				t.Fatalf("control: with no open head of #7 the repair read it %d times or asks to run again at %v: %v",
					readinessReadsOfSeven(fake)-reads, next, err)
			}
			conn := listenConn(t, ctx, r.pool, MergeWindowRefreshChannel)
			seedWindowHead(t, ctx, r.pool, "acme/widgets", 7, "main")
			var open bool
			if err := r.pool.QueryRow(ctx, `select state = 'open' from pull_request_heads where repo = 'acme/widgets' and number = 7`).Scan(&open); err != nil || !open {
				t.Fatalf("setup: the head write left #7 open: %t, %v", open, err)
			}
			if got := notificationsBeforeMarker(t, ctx, r.pool, conn, MergeWindowRefreshChannel); (len(got) > 0) != tc.owed {
				t.Fatalf("the head write that opens #7 woke the repair %d times, want a wake: %t", len(got), tc.owed)
			}
			seedWindowHead(t, ctx, r.pool, "acme/widgets", 7, "main")
			if got := notificationsBeforeMarker(t, ctx, r.pool, conn, MergeWindowRefreshChannel); len(got) != 0 {
				t.Fatalf("a second write of the open head of #7 woke the repair %d times, want none", len(got))
			}
			if next, err := r.refreshGitHubReadiness(ctx); tc.owed && (err != nil || next.IsZero()) {
				t.Fatalf("control: once #7 is open the repair that its wake runs asks for no later run: %v", err)
			}
		})
	}
}

// TestAHeadWriteThatOpensAPullRequestWhoseFactsAreUnreadWakesTheRepair: the sweep reads #7 of
// acme/widgets while Dispatch holds no open head of it, and the read owes nothing. Then an event
// makes its facts unread, or a policy fence of acme/widgets is recorded after the read and more
// than the settle margin ago, or a staging that passed holds #7 as a member while the default
// branch moves past the commit the read saw. The repair owes #7 a read, but it reads only open pull
// requests, so it reads nothing and asks for no later run. The head write that then records #7 as
// open wakes the repair, which reads #7. Where the window has not yet stored the repository, as at a
// start, and the head names the repository in another case than the facts, the head write still
// wakes the repair, which then waits for the window's first read.
//
// Fails where the head write wakes the repair only for a read that owes a retry, not for each read
// that the repair owes, or only where the window holds the repository: #7 stays unread until the
// repair runs for another reason or the next sweep.
func TestAHeadWriteThatOpensAPullRequestWhoseFactsAreUnreadWakesTheRepair(t *testing.T) {
	t.Parallel()
	const event = `update pull_request_window_facts set github_readiness_invalidated_at = clock_timestamp()
		where repo = 'acme/widgets' and number = 7`
	for _, tc := range []struct {
		name, unread, headRepo string
		noRepository           bool
	}{
		{name: "an event", unread: event, headRepo: "acme/widgets"},
		{name: "a policy fence", unread: `with facts as (update pull_request_window_facts
				set github_readiness = jsonb_set(github_readiness, '{read_at}', to_jsonb(clock_timestamp() - interval '1 minute'))
				where repo = 'acme/widgets' and number = 7 returning repo)
			insert into merge_window_readiness_policy_fences (repo, ruleset_id, recorded_at, witness)
			select repo, 4242, clock_timestamp() - interval '30 seconds', '{}' from facts`, headRepo: "acme/widgets"},
		{name: "an event before the window's first read", unread: event, headRepo: "Acme/Widgets", noRepository: true},
		{name: "a landing behind the base", unread: `with moved as (update merge_window_repositories set base_sha = 'base-2'
				where repo = 'acme/widgets' returning repo)
			insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, verdict)
			select repo, gen_random_uuid(), gen_random_uuid(), 'base-2', '[{"number":7,"head":"head-7"}]', '[]', 'passed' from moved`, headRepo: "acme/widgets"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			if tag, err := r.pool.Exec(ctx, `delete from pull_request_heads where repo = 'acme/widgets' and number = 7`); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("setup: leave #7 with no open head: %v, %d rows", err, tag.RowsAffected())
			}
			if err := r.sweepGitHubReadiness(ctx); err != nil {
				t.Fatal(err)
			}
			if tag, err := r.pool.Exec(ctx, tc.unread); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("setup: make the facts of #7 unread by %s: %v, %d rows", tc.name, err, tag.RowsAffected())
			}
			if tc.noRepository {
				if tag, err := r.pool.Exec(ctx, `delete from merge_window_repositories where repo = 'acme/widgets'`); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("setup: remove the window's row of acme/widgets: %v, %d rows", err, tag.RowsAffected())
				}
			}
			if readinessRetryOwed(t, r, "acme/widgets", 7) {
				t.Fatal("setup: the sweep's read of #7 owes a retry, so the wake of a retry would cover it")
			}
			reads := readinessReadsOfSeven(fake)
			if next, err := r.refreshGitHubReadiness(ctx); err != nil || !next.IsZero() || readinessReadsOfSeven(fake) != reads {
				t.Fatalf("control: with no open head of #7 the repair read it %d times or asks to run again at %v: %v",
					readinessReadsOfSeven(fake)-reads, next, err)
			}
			conn := listenConn(t, ctx, r.pool, MergeWindowRefreshChannel)
			seedWindowHead(t, ctx, r.pool, tc.headRepo, 7, "main")
			if got := notificationsBeforeMarker(t, ctx, r.pool, conn, MergeWindowRefreshChannel); len(got) == 0 {
				t.Fatalf("the head write that opens #7, whose facts %s made unread, woke the repair 0 times", tc.name)
			}
			next, err := r.refreshGitHubReadiness(ctx)
			switch {
			case tc.noRepository:
				if err != nil || next.IsZero() || readinessReadsOfSeven(fake) != reads {
					t.Fatalf("control: before the window's first read, the repair that the wake runs read #7 %d times and asks to run again at %v, want no read and a later run: %v",
						readinessReadsOfSeven(fake)-reads, next, err)
				}
			case err != nil || readinessReadsOfSeven(fake) == reads:
				t.Fatalf("control: once #7 is open the repair that its wake runs does not read it: %v", err)
			}
		})
	}
}

// TestAReadinessWriteWaitsForAHeadWriteThatOpensItsPullRequest: a head write that records #7 of
// acme/widgets as open has found that no read owes the repair a read of #7, and has not committed.
// The sweep then reads #7 as UNKNOWN. The sweep's write of that read waits for the head write's
// commit, so the repair that the sweep wakes sees the open head and asks to read #7 again.
//
// Fails where the sweep's write does not take the pull request's head lock: it commits its UNKNOWN
// and wakes the repair before the head is open, so the repair finds nothing to read, and the head
// write's commit wakes nobody.
func TestAReadinessWriteWaitsForAHeadWriteThatOpensItsPullRequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("UNKNOWN", "base")}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if tag, err := r.pool.Exec(ctx, `delete from pull_request_heads where repo = 'acme/widgets' and number = 7`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("setup: leave #7 with no head: %v, %d rows", err, tag.RowsAffected())
	}
	conn := listenConn(t, ctx, r.pool, MergeWindowRefreshChannel)
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := storetest.LetSitIdle(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordObservedTaskPullHead(ctx, tx, nil, PullRequestHead{
		Repo: "acme/widgets", Number: 7, HeadSHA: "head-7", HeadRef: "branch-7", BaseRef: "main", State: "open",
	}); err != nil {
		t.Fatal(err)
	}
	var writer int32
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&writer); err != nil {
		t.Fatal(err)
	}
	swept := make(chan error, 1)
	go func() { swept <- r.sweepGitHubReadiness(ctx) }()
	early := false
	testwait.Until(t, "the sweep to wait for the head write's lock or end", func() (bool, bool) {
		select {
		case err := <-swept:
			if err != nil {
				t.Error(err)
			}
			early = true
			return true, true
		default:
		}
		var waiting bool
		if err := r.pool.QueryRow(ctx, `select exists (select from pg_locks l join pg_database d on d.oid = l.database
			cross join (select `+store.PullRequestHeadAdvisoryKey+` as k) head
			where l.locktype = 'advisory' and not l.granted and d.datname = current_database()
			and l.classid::bigint = (head.k >> 32) & 4294967295 and l.objid::bigint = head.k & 4294967295 and l.objsubid = 1
			and $2::int = any(pg_blocking_pids(l.pid)))`, store.PullRequestHeadLockArg("acme/widgets", 7), writer).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	if early {
		t.Fatal("the sweep stored its read of #7 while a head write that opens #7 had not committed")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the sweep after the head write's commit", swept); err != nil {
		t.Fatal(err)
	}
	if !readinessRetryOwed(t, r, "acme/widgets", 7) {
		t.Fatal("control: the sweep's read of UNKNOWN owes the repair no read of #7")
	}
	if got := notificationsBeforeMarker(t, ctx, r.pool, conn, MergeWindowRefreshChannel); len(got) == 0 {
		t.Fatal("nothing woke the repair after the sweep's read of UNKNOWN and the open head of #7")
	}
	if next, err := r.refreshGitHubReadiness(ctx); err != nil || next.IsZero() {
		t.Fatalf("the repair, once woken, asks for no later read of #7: %v", err)
	}
}

// TestAReadinessWriteStandsBesideATaskLaunchOfItsPullRequest: a task launch tries the head lock of
// #7 shared and without a wait, and refuses the launch where it does not get it. The readiness
// write takes that lock shared too, so the sweep ends while a launch holds it.
//
// Fails where the readiness write takes the head lock exclusively: it waits for the launch, and a
// launch that comes while the write runs is refused though the head did not change.
func TestAReadinessWriteStandsBesideATaskLaunchOfItsPullRequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("UNKNOWN", "base")}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := storetest.LetSitIdle(ctx, tx); err != nil {
		t.Fatal(err)
	}
	var launch int32
	var locked bool
	if err := tx.QueryRow(ctx, `select pg_backend_pid(), pg_try_advisory_xact_lock_shared(`+store.PullRequestHeadLockKey+`)
		from (values ($2::bigint)) pr(number)`, "acme/widgets", 7).Scan(&launch, &locked); err != nil || !locked {
		t.Fatalf("setup: a task launch's try of the head lock of #7: %t, %v", locked, err)
	}
	swept := make(chan error, 1)
	go func() { swept <- r.sweepGitHubReadiness(ctx) }()
	waited := testwait.Until(t, "the sweep to end or to wait for the task launch's head lock", func() (bool, bool) {
		select {
		case err := <-swept:
			if err != nil {
				t.Error(err)
			}
			return false, true
		default:
		}
		var waiting bool
		if err := r.pool.QueryRow(ctx, `select exists (select from pg_locks l join pg_database d on d.oid = l.database
			where l.locktype = 'advisory' and not l.granted and d.datname = current_database()
			and $1::int = any(pg_blocking_pids(l.pid)))`, launch).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	if waited {
		t.Fatal("the sweep's write of #7 waits for a task launch that holds the head lock of #7 shared, so a launch during that write is refused")
	}
	if !readinessRetryOwed(t, r, "acme/widgets", 7) {
		t.Fatal("control: the sweep stored no read of #7 that owes the repair a read")
	}
}

// TestAMoveThatKeysAnOpenHeadUnderItsParentWakesTheRepairTheParentOwes: Dispatch holds the open
// head of upstream/widgets#95 under the fork's key, acme/widgets, so the repair of upstream/widgets
// finds no open head of #95 to read where a read of #95 owes it one (Retry). The move that keys the
// head under upstream/widgets opens #95 there, and wakes the repair where the read owes one.
//
// Fails where the move keys the open head under its parent and wakes no repair, which leaves #95
// without a conflict result until the next sweep.
func TestAMoveThatKeysAnOpenHeadUnderItsParentWakesTheRepairTheParentOwes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		owed bool
	}{
		{"owed", true},
		{"nothing owed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			const number = 95
			seedWindowRepositoryRow(t, ctx, pool, parentRepo, nil)
			if _, err := pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha, github_readiness_fence)
				values ($1, $2, $3, jsonb_build_object('retry', $4::boolean))`, parentRepo, number, formerH1, tc.owed); err != nil {
				t.Fatalf("setup: store the facts of %s#%d: %v", parentRepo, number, err)
			}
			if _, err := pool.Exec(ctx, `
				insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, url)
				values ($1, $2, $3, 'legion/work', 'main', 'open', now(), $4)`, forkRepo, number, formerH1, parentURL(number)); err != nil {
				t.Fatalf("setup: store the open head of %s#%d under %s: %v", parentRepo, number, forkRepo, err)
			}
			conn := listenConn(t, ctx, pool, MergeWindowRefreshChannel)
			moveOntoTheParentsRow(t, ctx, pool, number)
			var open, left bool
			if err := pool.QueryRow(ctx, `select
				exists (select from pull_request_heads where repo = $1 and number = $3 and state = 'open'),
				exists (select from pull_request_heads where repo = $2 and number = $3)`, parentRepo, forkRepo, number).Scan(&open, &left); err != nil || !open || left {
				t.Fatalf("setup: after the move %s#%d is open: %t, and a row stays under %s: %t; %v", parentRepo, number, open, forkRepo, left, err)
			}
			if got := notificationsBeforeMarker(t, ctx, pool, conn, MergeWindowRefreshChannel); (len(got) > 0) != tc.owed {
				t.Fatalf("the move that keys the open head of #%d under %s woke the repair %d times, want a wake: %t", number, parentRepo, len(got), tc.owed)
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

// GitHub keeps a CONFLICTING answer from the base it last computed the pull request's test merge
// on, and computes again only later: after the default branch moves, it can answer CONFLICTING
// with baseRefOid at a commit that the branch has left and no test merge at the tip. On 2027-01-01
// such answers made 17 members of 8 stagings leave as not_mergeable, though each head merged clean
// on main as it stood when its staging ended. A CONFLICTING answer counts only at the tip that the
// read saw: GitHub names that tip as baseRefOid, or as the first parent of its test merge of the
// current head. Any other CONFLICTING answer is pending, as UNKNOWN is: the sweep covers the pull
// request, the repair asks again within seconds, and GitHub's answer at the tip decides. A conflict
// at the tip is read in full, with its rules and head checks, since the merge bot judges a staged
// member by them where its own merge of the head is clean.
//
// Fails where the read stores each CONFLICTING answer as a conflict at the tip that it read, or
// stores a conflict at the tip without its rules and head checks.
func TestAConflictGitHubAnsweredAtAnOlderBaseIsPending(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		baseRefOID, mergeParent, mergeHead string
		pending                            bool
	}{
		"older_base_and_no_test_merge":             {baseRefOID: "older-base", pending: true},
		"older_base_and_older_test_merge":          {baseRefOID: "older-base", mergeParent: "older-base", pending: true},
		"test_merge_on_the_tip_of_an_earlier_head": {baseRefOID: "older-base", mergeParent: "base", mergeHead: "head-6", pending: true},
		"tip_as_base":           {baseRefOID: "base"},
		"test_merge_on_the_tip": {baseRefOID: "older-base", mergeParent: "base"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			clk := clocktest.New(windowTestStart)
			r, fake := newReadinessTestReconcileWithClock(t, clk)
			pull := readinessTestPull("CONFLICTING", c.mergeParent)
			if c.mergeParent == "" {
				pull["potentialMergeCommit"] = nil
			}
			if c.mergeHead != "" {
				pull["potentialMergeCommit"].(map[string]any)["parents"] = map[string]any{"nodes": []any{map[string]any{"oid": c.mergeParent}, map[string]any{"oid": c.mergeHead}}}
			}
			pull["baseRefOid"] = c.baseRefOID
			fake.pulls = []map[string]any{pull}
			primeReadiness(t, r)
			got := readGitHubReadinessTest(t, r)
			_, admission := readinessSnapshotOfSeven(t, ctx, r)
			if !c.pending {
				if got["conflict"] != "CONFLICTING" || got["mergeability_pending"] != nil || got["base"] != "base" ||
					admission.Reason != "GitHub answers that #7 conflicts with main" {
					t.Fatalf("GitHub's CONFLICTING at the tip that the read saw did not keep #7 out as a conflict: %v, %+v", got, admission)
				}
				if got["non_candidate"] != nil || got["rules"] == nil || got["head_checks"] == nil {
					t.Fatalf("the read of a conflict at the tip left out the rules or the head checks, which the bot judges a staged member by after its own merge: %v", got)
				}
				return
			}
			if got["conflict"] != "UNKNOWN" || got["mergeability_pending"] != true || got["base"] != "base" ||
				admission.Ready || admission.Fact != mergewindow.UnreadMergeability {
				t.Fatalf("GitHub's CONFLICTING at an older base counted as a conflict at the tip: %v, %+v", got, admission)
			}
			reads := readinessReadsOfSeven(fake)
			wait := readinessConflictAsked(t, r, clk)
			if wait <= 0 || wait > 5*time.Second || readinessReadsOfSeven(fake) != reads {
				t.Fatalf("after a CONFLICTING answer at an older base the repair asks again in %v, with %d reads at once; want within 5s and none at once",
					wait, readinessReadsOfSeven(fake)-reads)
			}
			fake.mu.Lock()
			maps.Copy(pull, readinessTestPull("MERGEABLE", "base"))
			pull["baseRefOid"] = "base"
			fake.mu.Unlock()
			clk.Advance(wait)
			if again := readinessConflictAsked(t, r, clk); again != 0 {
				t.Errorf("after GitHub's answer at the tip the repair asks again in %v, want never", again)
			}
			if got := readGitHubReadinessTest(t, r); got["conflict"] != "MERGEABLE" || got["mergeability_pending"] != nil {
				t.Fatalf("GitHub's answer at the tip did not replace the pending one: %v", got)
			}
		})
	}
}

// A conflict at the tip counts as read only with its rules: the merge bot judges a staged member by
// them where its own merge of the head is clean. A read whose rules fail leaves the pull request
// uncovered and not ready, and the next read stores the conflict with its rules and head checks.
//
// Fails where a conflict at the tip counts as read without its rules.
func TestACensusCountsAConflictAtTheTipOnlyWithItsRules(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	pull := readinessTestPull("CONFLICTING", "base")
	pull["baseRefOid"] = "base"
	fake.mu.Lock()
	fake.pulls, fake.readinessRulesFail = []map[string]any{pull}, true
	fake.mu.Unlock()
	if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) {
		t.Fatalf("a read of a conflict at the tip whose rules failed = %v; want it incomplete", err)
	}
	if got := readGitHubReadinessTest(t, r); got["rules"] != nil || got["head_checks"] != nil {
		t.Fatalf("a read whose rules failed stored rules or head checks for #7: %v", got)
	}
	if _, _, got := readinessVerdicts(t, r); got[7].Ready {
		t.Fatalf("after a read whose rules failed the window reads #7 as %+v; want it not ready", got[7])
	}
	fake.mu.Lock()
	fake.readinessRulesFail = false
	fake.mu.Unlock()
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatalf("a read of a conflict at the tip with its rules = %v; want it complete", err)
	}
	if got := readGitHubReadinessTest(t, r); got["conflict"] != "CONFLICTING" || got["rules"] == nil || got["head_checks"] == nil {
		t.Fatalf("the read of a conflict at the tip left out its rules or head checks: %v", got)
	}
}
