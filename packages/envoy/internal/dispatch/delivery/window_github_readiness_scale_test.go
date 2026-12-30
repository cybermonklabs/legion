package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

type censusPacingClock struct{ *clocktest.Fake }

// Sleep advances the test clock by the requested pacing delay.
func (c censusPacingClock) Sleep(ctx context.Context, d time.Duration) error {
	if d > 0 {
		c.Advance(d)
	}
	return ctx.Err()
}

// TestGitHubReadinessCensusesFitSeparateBudgets paces both censuses, confirms
// all subjects are covered and checks which candidates require full rollups.
func TestGitHubReadinessCensusesFitSeparateBudgets(t *testing.T) {
	t.Parallel()
	const pulls, candidates = 1100, 578
	const candidateRefs, rejectedRefs = 80, 70
	const repo = "acme/widgets"
	ctx := t.Context()
	clock := censusPacingClock{clocktest.New(windowTestStart)}
	r, fake := newReadinessTestReconcileWithClock(t, clock)
	r.WithEveryPullRequest([]string{repo})
	fake.pulls = make([]map[string]any, 0, pulls)
	fake.readinessPages = map[string]map[string]any{}
	bases := make([]string, 0, pulls)
	longRollups := 0
	for n := 1; n <= pulls; n++ {
		branch, base := "main", "base"
		switch {
		case n < candidateRefs:
			branch = fmt.Sprintf("candidate-%d", n)
		case n > candidates && n <= candidates+rejectedRefs:
			branch = fmt.Sprintf("rejected-%d", n-candidates)
		}
		if branch != "main" {
			base = "base-" + branch
		}
		bases = append(bases, branch)
		p := windowTestPull(n, branch)
		head := fmt.Sprintf("head-%d", n)
		p["baseRef"] = map[string]any{"target": map[string]any{"oid": base}}
		p["reviewDecision"], p["mergeable"] = "APPROVED", "MERGEABLE"
		p["potentialMergeCommit"] = map[string]any{"oid": fmt.Sprintf("merge-%d", n), "statusCheckRollup": nil,
			"parents": map[string]any{"nodes": []any{map[string]any{"oid": base}, map[string]any{"oid": head}}}}
		if n < candidateRefs && n%4 == 0 {
			p["stack"] = map[string]any{"number": n, "baseRefName": "main"}
		}
		if n > candidates {
			p["reviewDecision"] = "REVIEW_REQUIRED"
		}
		checks := 1
		if n%11 == 0 {
			checks = 101
			longRollups++
			if n%77 == 0 {
				checks = 201
			}
			if n == 11 {
				checks = 326
			}
		}
		for start := 0; start < checks; start += 100 {
			end := min(start+100, checks)
			nodes := make([]any, 0, end-start)
			for pos := start; pos < end; pos++ {
				name := "optional"
				if pos == 0 {
					name = "ci-ok"
				}
				nodes = append(nodes, map[string]any{"id": fmt.Sprintf("%d:%d", n, pos), "__typename": "CheckRun",
					"databaseId": n*1000 + pos, "name": name, "status": "COMPLETED", "conclusion": "SUCCESS"})
			}
			page := map[string]any{"commit": map[string]any{"oid": head}, "contexts": map[string]any{
				"totalCount": checks, "pageInfo": map[string]any{"hasNextPage": end < checks, "endCursor": fmt.Sprint(end)}, "nodes": nodes}}
			if start == 0 {
				p["statusCheckRollup"] = page
			} else if n <= candidates {
				fake.readinessPages[head+":"+fmt.Sprint(start)] = page
			}
		}
		fake.pulls = append(fake.pulls, p)
	}
	if longRollups != 100 {
		t.Fatalf("fixture has %d long rollups, want 100 of %d", longRollups, pulls)
	}
	if _, err := r.pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state)
		select $1, n, 'head-' || n, 'branch-' || n, base_ref, 'open'
		from unnest($2::text[]) with ordinality as p(base_ref, n)
		on conflict (repo, number) do update set base_ref=excluded.base_ref`, repo, bases); err != nil {
		t.Fatal(err)
	}
	var rollupReads atomic.Int32
	fake.readinessQueryTime = func(_, query string) {
		switch {
		case strings.Contains(query, "pullRequests(states:OPEN") && strings.Contains(query, "latestOpinionatedReviews") && !strings.Contains(query, "statusCheckRollup"):
			clock.Advance(5700 * time.Millisecond)
		case strings.Contains(query, "object(oid:"):
			clock.Advance(190 * time.Millisecond)
		case strings.Contains(query, "statusCheckRollup"):
			n := strings.Count(query, "pullRequest(number:")
			if n == 0 {
				n = 20
			}
			rollupReads.Add(int32(n))
			clock.Advance(time.Duration(n) * 110 * time.Millisecond)
		case strings.Contains(query, "pullRequests(states:OPEN") && strings.Contains(query, "potentialMergeCommit"):
			clock.Advance(2450 * time.Millisecond)
		case strings.Contains(query, "pullRequests(states:OPEN"):
			clock.Advance(1700 * time.Millisecond)
		default:
			clock.Advance(200 * time.Millisecond)
		}
	}
	var ruleMu sync.Mutex
	ruleReads := map[string]int{}
	fake.readinessRuleTime = func(ref string) {
		clock.Advance(500 * time.Millisecond)
		ruleMu.Lock()
		ruleReads[ref]++
		ruleMu.Unlock()
	}
	start := clock.Now()
	if err := r.Pass(ctx); err != nil || clock.Now().Sub(start) >= windowPassTimeout {
		t.Fatalf("ordinary census took %v (limit %v): %v", clock.Now().Sub(start), windowPassTimeout, err)
	}
	read, err := ReadWindow(ctx, r.pool, repo)
	if err != nil || read.Repository == nil || read.Repository.GitHubReadinessCompleteAt != nil {
		t.Fatalf("ordinary census stamped readiness coverage: %+v, %v", read.Repository, err)
	}
	ruleMu.Lock()
	clear(ruleReads)
	ruleMu.Unlock()
	start = clock.Now()
	err = r.sweepGitHubReadiness(ctx)
	elapsed := clock.Now().Sub(start)
	if err != nil || elapsed >= windowReadinessSweepTimeout {
		t.Errorf("readiness census took %v (attempt bound %v): %v", elapsed, windowReadinessSweepTimeout, err)
	}
	if elapsed < 3*time.Minute {
		t.Errorf("readiness census took %v; the simulated GitHub reads and their pacing should take at least three minutes", elapsed)
	}
	ruleMu.Lock()
	totalReads, unnecessary := 0, 0
	for ref, count := range ruleReads {
		totalReads += count
		if strings.HasPrefix(ref, "rejected-") {
			unnecessary += count
		}
	}
	ruleMu.Unlock()
	if totalReads != 1 || unnecessary != 0 {
		t.Errorf("sweep read rules %d times, %d on refs used only by rejected subjects; want one read of main",
			totalReads, unnecessary)
	}
	expanded := int(rollupReads.Load())
	wantExpanded := candidates - (candidateRefs - 1) + (candidateRefs-1)/4
	if expanded != wantExpanded {
		t.Errorf("sweep expanded %d rollups, want %d candidates whose trunk is main", expanded, wantExpanded)
	}
	t.Logf("readiness census of %d subjects (%d plausible before checking the trunk), %d expanded candidates and %d rules lookups took %v with pacing",
		pulls, candidates, expanded, totalReads, elapsed)
	var count int
	if err := r.pool.QueryRow(ctx, `select count(*) from pull_request_window_facts
		where repo = $1 and github_readiness is not null`, repo).Scan(&count); err != nil || count != pulls {
		t.Fatalf("sweep covered %d/%d subjects: %v", count, pulls, err)
	}
	var nativeRules *string
	var otherHasRules bool
	if err := r.pool.QueryRow(ctx, `select
		(select github_readiness->'rules'->>'ref' from pull_request_window_facts where repo=$1 and number=4),
		(select github_readiness->'rules' <> 'null'::jsonb from pull_request_window_facts where repo=$1 and number=3)`,
		repo).Scan(&nativeRules, &otherHasRules); err != nil || nativeRules == nil || *nativeRules != "main" || otherHasRules {
		t.Fatalf("want main's rules for native layer #4 and no rules for non-default #3: %v, %t, %v", nativeRules, otherHasRules, err)
	}
	read, err = ReadWindow(ctx, r.pool, repo)
	if err != nil || read.Repository == nil || read.Repository.GitHubReadinessCompleteAt == nil {
		t.Fatalf("complete sweep did not stamp readiness coverage: %+v, %v", read.Repository, err)
	}
}

func TestGitHubReadinessCensusReadsNonTrunkRulesOnlyForExactTaskHead(t *testing.T) {
	t.Parallel()
	const repo, branch = "acme/widgets", "release"
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	seedWindowRepository(t, ctx, r.pool)
	seedLinkIssues(t, ctx, r.pool, 1)
	seedWindowHead(t, ctx, r.pool, repo, 8, branch)
	if err := ConfigureTaskReadinessRepositories(ctx, r.pool, []string{repo}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `
		update pull_request_heads set base_ref = 'release' where repo = 'acme/widgets' and number = 7;
		insert into workflow_task_slots (issue_key, task_key, task_id) values ('LINK-1', 'default/work', 'work');
		insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
		values ('acme/widgets', 7, 'LINK-1', 'default/work'), ('acme/widgets', 8, 'LINK-1', 'default/work')`); err != nil {
		t.Fatal(err)
	}

	exact := readinessTestPull("MERGEABLE", "base")
	exact["baseRefName"] = branch
	moved := windowTestPull(8, branch)
	moved["headRefOid"] = "new-head-8"
	moved["reviewDecision"], moved["mergeable"], moved["readinessHead"] = "APPROVED", "UNKNOWN", nil
	moved["baseRef"] = map[string]any{"target": map[string]any{"oid": "base"}}
	fake.pulls = []map[string]any{exact, moved}
	fake.readinessRuleTime = func(ref string) {
		if ref != branch {
			t.Errorf("the census read rules on %q, want %q", ref, branch)
		}
	}
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	var ref, head, merge, movedHead, movedRules *string
	if err := r.pool.QueryRow(ctx, `
		select exact.github_readiness#>>'{rules,ref}', exact.github_readiness#>>'{head_checks,commit}',
			exact.github_readiness#>>'{merge_checks,commit}', moved.github_readiness->>'head',
			moved.github_readiness#>>'{rules,ref}'
		from pull_request_window_facts exact join pull_request_window_facts moved using (repo)
		where exact.repo = $1 and exact.number = 7 and moved.number = 8`, repo).
		Scan(&ref, &head, &merge, &movedHead, &movedRules); err != nil {
		t.Fatal(err)
	}
	if ref == nil || *ref != branch || head == nil || *head != "head-7" || merge == nil || *merge != "test-merge" {
		t.Fatalf("exact task pull: rules ref %v, head checks %v, merge checks %v; want release, head-7, test-merge", ref, head, merge)
	}
	if movedHead == nil || *movedHead != "new-head-8" || movedRules != nil {
		t.Fatalf("moved task pull: head %v, rules ref %v; want its new head recorded without expanding checks", movedHead, movedRules)
	}
}

// TestGitHubReadinessLeavesLegacyRepositoryQueriesUnchanged checks that only
// the configured repository gets the independent observation.
func TestGitHubReadinessLeavesLegacyRepositoryQueriesUnchanged(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t, "acme/widgets", "acme/legacy")
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	seedWindowHead(t, ctx, r.pool, "acme/legacy", 7, "main")
	fake.readinessQueryTime = func(repo, query string) {
		if repo == "acme/legacy" && strings.Contains(query, "pullRequests(states:OPEN") &&
			(!strings.Contains(query, "first:100") || !strings.Contains(query, "latestOpinionatedReviews") ||
				strings.Contains(query, "statusCheckRollup") || strings.Contains(query, "potentialMergeCommit")) {
			t.Errorf("legacy repository received an expanded census: %s", query)
		}
	}
	primeReadiness(t, r)
	var ready, legacy int
	if err := r.pool.QueryRow(ctx, `select count(*) filter (where repo='acme/widgets'),
		count(*) filter (where repo='acme/legacy') from pull_request_window_facts
		where github_readiness is not null`).Scan(&ready, &legacy); err != nil || ready != 1 || legacy != 0 {
		t.Fatalf("facts from configured and legacy repos = %d and %d, want 1 and 0: %v", ready, legacy, err)
	}
}

func TestGitHubReadinessBackstopKeepsOnlyCompleteCoverage(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const repo = "acme/widgets"
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	var buffer lockedBuffer
	r.logger = slog.New(slog.NewJSONHandler(&buffer, nil))
	waitForSweep := func(n int) *time.Time {
		t.Helper()
		testwait.Until(t, "the readiness census completed", func() (any, bool) {
			count := 0
			for _, record := range loggedRecords(&buffer) {
				if record["msg"] == "dispatch: merge window readiness census" {
					count++
				}
			}
			return count, count == n
		})
		var coverage *time.Time
		if err := r.pool.QueryRow(ctx, `select github_readiness_complete_at from merge_window_repositories
			where repo=$1`, repo).Scan(&coverage); err != nil {
			t.Fatal(err)
		}
		return coverage
	}
	fake.omitDirect = map[int]bool{7: true}
	wake := make(chan struct{}, 1)
	clock := startReadinessLoop(t, r, windowReadinessSweepLease, func(ctx context.Context, leases duty.Leases) {
		go r.runGitHubReadinessSweep(ctx, leases, wake)
	})
	if got := waitForSweep(1); got != nil {
		t.Fatalf("a census with a missing alias stamped coverage at %v", got)
	}
	fake.mu.Lock()
	delete(fake.omitDirect, 7)
	fake.mu.Unlock()
	retry := windowTestStart.Add(windowReadinessRetry)
	clock.AwaitArmedAt(t, "the incomplete readiness census retry", retry)
	if _, err := r.pool.Exec(ctx, `update merge_window_repositories
		set github_readiness_retry_at = clock_timestamp() where repo = $1`, repo); err != nil {
		t.Fatal(err)
	}
	clock.Set(retry)
	covered := waitForSweep(2)
	if covered == nil {
		t.Fatal("the complete readiness census recorded no coverage")
	}
	fake.mu.Lock()
	fake.omitDirect[7] = true
	fake.mu.Unlock()
	if err := recordWindowGap(ctx, r.pool, repo, "new gap during the test"); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * windowWakeGap)
	wake <- struct{}{}
	if got := waitForSweep(3); got == nil || !got.Equal(*covered) {
		t.Fatalf("the incomplete census for the gap replaced coverage %v with %v", covered, got)
	}
}

func holdWindowLeaseElsewhere(t *testing.T, r *WindowReconcile, lease string) (release func()) {
	t.Helper()
	sibling, err := pgx.ConnectConfig(t.Context(), r.pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sibling.Close(context.Background()) })
	if _, err := sibling.Exec(t.Context(), `select pg_advisory_lock($1, hashtext($2))`, duty.LeaseNamespace, lease); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if _, err := sibling.Exec(t.Context(), `select pg_advisory_unlock($1, hashtext($2))`, duty.LeaseNamespace, lease); err != nil {
			t.Fatal(err)
		}
	}
}

func awaitLeaseLine(t *testing.T, buffer *lockedBuffer, message, lease string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%q of %s", message, lease), func() (any, bool) {
		records := loggedRecords(buffer)
		return len(records), slices.ContainsFunc(records, func(record map[string]any) bool {
			return record["msg"] == message && record["lease"] == lease
		})
	})
}

func startReadinessLoop(t *testing.T, r *WindowReconcile, lease string, loop func(context.Context, duty.Leases)) *clocktest.Fake {
	t.Helper()
	callers, err := r.pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := callers.For(lease)
	if err != nil {
		t.Fatal(err)
	}
	clock := clocktest.New(windowTestStart)
	r.clock = clock
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	loop(ctx, leases)
	return clock
}

func TestAReadinessSweepASiblingHoldsRunsOnceTheLeaseIsFree(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	var buffer lockedBuffer
	r.logger = slog.New(slog.NewJSONHandler(&buffer, nil))
	covered := func() bool {
		t.Helper()
		var swept bool
		if err := r.pool.QueryRow(t.Context(), `select github_readiness_complete_at is not null from merge_window_repositories
			where repo = 'acme/widgets'`).Scan(&swept); err != nil {
			t.Fatal(err)
		}
		return swept
	}
	release := holdWindowLeaseElsewhere(t, r, windowReadinessSweepLease)
	clock := startReadinessLoop(t, r, windowReadinessSweepLease, func(ctx context.Context, leases duty.Leases) {
		go r.runGitHubReadinessSweep(ctx, leases, nil)
	})
	awaitLeaseLine(t, &buffer, "dispatch duty: leased pass skipped", windowReadinessSweepLease)
	if covered() {
		t.Fatal("a sweep covered the repository while the sibling held its lease")
	}
	release()
	clock.Set(clock.AwaitArmed(t, "the retry after the skipped lease", 1)[0])
	awaitLeaseLine(t, &buffer, "dispatch duty: leased pass ran", windowReadinessSweepLease)
	if !covered() {
		t.Fatal("the sweep that took the free lease did not cover the repository")
	}
}

func TestReadinessBackstopSharesFailedCensusRetryAcrossReplicas(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	ctx := t.Context()
	first, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	if err := first.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	fake.omitDirect = map[int]bool{7: true}
	listReads := func() int {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return fake.listReads
	}
	before := listReads()
	start := func(r *WindowReconcile, reservation string) *clocktest.Fake {
		t.Helper()
		var logs lockedBuffer
		r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
		clock := startReadinessLoop(t, r, reservation, func(ctx context.Context, leases duty.Leases) {
			go r.runGitHubReadinessSweep(ctx, leases, nil)
		})
		awaitLeaseLine(t, &logs, "dispatch duty: leased pass ran", windowReadinessSweepLease)
		return clock
	}
	start(first, "first readiness replica")
	if got := listReads(); got != before+1 {
		t.Fatalf("the first replica listed the repository %d times, want 1", got-before)
	}
	second := NewWindowReconcile(first.pool, first.github, first.ci, []string{repo}, nil).
		WithGitHubReadiness([]string{repo}, nil)
	clock := start(second, "second readiness replica")
	if got := listReads(); got != before+1 {
		t.Fatalf("the second replica repeated the failed census before the retry was due: %d listings", got-before)
	}
	retry := clock.AwaitArmed(t, "the sibling's recorded retry", 1)[0]
	if !retry.After(clock.Now().Add(windowReadinessRetry - time.Minute)) {
		t.Fatalf("the sibling armed the retry too early: %v", retry)
	}
	fake.mu.Lock()
	delete(fake.omitDirect, 7)
	fake.mu.Unlock()
	if _, err := first.pool.Exec(ctx, `update merge_window_repositories
		set github_readiness_retry_at = clock_timestamp() where repo = $1`, repo); err != nil {
		t.Fatal(err)
	}
	clock.Set(retry)
	testwait.Until(t, "the sibling to complete the census at its deadline", func() (any, bool) {
		var covered bool
		err := first.pool.QueryRow(ctx, `select github_readiness_complete_at is not null
			from merge_window_repositories where repo = $1`, repo).Scan(&covered)
		return err, err == nil && covered
	})
	if got := listReads(); got != before+2 {
		t.Fatalf("the replicas made %d listings through one retry, want 2", got-before)
	}
}

func TestReadinessBackstopSkipsCoveredRepository(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	primeReadiness(t, r)
	listed := fake.listReads
	var buffer lockedBuffer
	r.logger = slog.New(slog.NewJSONHandler(&buffer, nil))
	ctx, cancel := context.WithCancel(t.Context())
	hub := &pglisten.Hub{Owner: "readiness-backstop-test", Dial: r.pool.Listener}
	notifications := hub.Wake(MergeWindowReadinessBackstopChannel)
	hubDone := make(chan struct{})
	go func() {
		defer close(hubDone)
		hub.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "readiness gap hub shutdown", hubDone)
	})
	testwait.Receive(t, "the hub listening for gaps", notifications)
	clock := startReadinessLoop(t, r, windowReadinessSweepLease, func(ctx context.Context, leases duty.Leases) {
		go r.runGitHubReadinessSweep(ctx, leases, notifications)
	})
	awaitLeaseLine(t, &buffer, "dispatch duty: leased pass ran", windowReadinessSweepLease)
	if fake.listReads != listed {
		t.Errorf("a repository with no gap was listed %d more times", fake.listReads-listed)
	}
	clock.Advance(2 * windowWakeGap)
	if err := recordWindowGap(ctx, r.pool, "acme/widgets", "readiness evidence may have been lost"); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "a census for the committed gap", func() (any, bool) {
		records := loggedRecords(&buffer)
		return records, slices.ContainsFunc(records, func(record map[string]any) bool {
			return record["scope"] == "recorded event gap" && record["outcome"] == "complete"
		})
	})
}

func TestReadinessBackstopKeepsUncoveredDeliveryGap(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const repo = "acme/widgets"
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	primeReadiness(t, r)
	r.WithEventFeed(CaughtUpWindowEventFeed())
	started := r.clock.Now()
	coverage := started.Add(-windowGapKeep - 2*24*time.Hour)
	if _, err := r.pool.Exec(ctx, `update merge_window_repositories
		set github_readiness_complete_at = $2 where repo = $1`, repo, coverage); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `insert into merge_window_event_gaps (repo, reason, recorded_at)
		values ($1, 'already covered', $2), ($1, 'still owed', $3)`,
		repo, coverage.Add(-24*time.Hour), coverage.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	assertGaps := func(want []string) {
		t.Helper()
		rows, err := r.pool.Query(ctx, `select reason from merge_window_event_gaps where repo = $1 order by reason`, repo)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("recorded gaps = %v, want %v: %v", got, want, err)
		}
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatal(err)
	}
	assertGaps([]string{"still owed"})
	if _, err := r.readOwedGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatal(err)
	}
	assertGaps(nil)
}

func TestAReadinessRepairASiblingHoldsRunsOnceTheLeaseIsFree(t *testing.T) {
	t.Parallel()
	r, fake, _ := newPrimedReadinessIntake(t)
	fake.direct[7] = readinessTestPull("MERGEABLE", "base")
	if _, err := r.pool.Exec(t.Context(), `update pull_request_window_facts set github_readiness_invalidated_at = clock_timestamp()
		where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
	owed := func() bool {
		t.Helper()
		var invalidated bool
		if err := r.pool.QueryRow(t.Context(), `select github_readiness_invalidated_at >= (github_readiness->>'read_at')::timestamptz
			from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&invalidated); err != nil {
			t.Fatal(err)
		}
		return invalidated
	}
	var buffer lockedBuffer
	r.logger = slog.New(slog.NewJSONHandler(&buffer, nil))
	release := holdWindowLeaseElsewhere(t, r, windowReadinessRepairLease)
	clock := startReadinessLoop(t, r, windowReadinessRepairLease, func(ctx context.Context, leases duty.Leases) {
		r.splitReadinessWake(ctx, leases, make(chan struct{}))
	})
	awaitLeaseLine(t, &buffer, "dispatch duty: leased pass skipped", windowReadinessRepairLease)
	if !owed() {
		t.Fatal("the invalidated observation was read again while the sibling held the repair's lease")
	}
	release()
	retry := windowTestStart.Add(windowWakeGap)
	clock.AwaitArmedAt(t, "the repair's next try", retry)
	clock.Set(retry)
	awaitLeaseLine(t, &buffer, "dispatch duty: leased pass ran", windowReadinessRepairLease)
	if owed() {
		t.Fatal("the repair that took the free lease left the observation unread")
	}
}

func TestReadinessFindsDuePullsInALargeJournal(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, _ := newReadinessTestReconcile(t)
	seedWindowRepository(t, ctx, r.pool)
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		update pull_request_heads set state = 'merged' where repo = 'acme/widgets' and number = 7;
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, checked_at)
		select 'acme/widgets', n, 'head-' || n, 'branch-' || n, 'main',
			case when n < 1900 then 'open' else 'merged' end, now() - interval '1 hour'
		from generate_series(1000, 1899) n;
		insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
		select 'acme/widgets', n, 'head-' || n,
			case when n < 1900 then jsonb_build_object(
				'read_at', now() - make_interval(secs => 360 + n % 45), 'head', 'head-' || n,
				'base_ref', 'main', 'base', 'old', 'review', 'APPROVED', 'conflict', 'MERGEABLE') end
		from generate_series(1000, 1899) n;
		update merge_window_repositories set base_sha = 'push-0', base_moved_at = now()
		where repo = 'acme/widgets';
		insert into merge_window_events (repo, number, head, kind, source, source_id, event_at, recorded_at)
		select 'acme/widgets', 0, 'push-' || n, 'main_push', 'github', 'push-' || n,
			now() - make_interval(mins => n * 5), now() - make_interval(mins => n * 5)
		from generate_series(0, 8599) n;
		insert into merge_window_events (repo, number, head, kind, source, source_id, event_at, recorded_at)
		select 'acme/widgets', 1000 + n % 300, 'head-' || n, 'push', 'github', 'e-' || n,
			now() - make_interval(secs => n * 10), now() - make_interval(secs => n * 10)
		from generate_series(1, 10000) n;
		analyze pull_request_heads;
		analyze pull_request_window_facts;
		analyze merge_window_events;
		analyze merge_window_repositories;
		set local statement_timeout = '12s'`); err != nil {
		t.Fatal(err)
	}
	var pulls int
	var seconds float64
	started := time.Now()
	if err := tx.QueryRow(ctx, windowReadinessDue+`
		select count(*), extract(epoch from min(greatest(due_at, statement_timestamp())) - statement_timestamp())::float8
		from due where due_at is not null having count(*) > 0`,
		r.readiness, windowReadinessRetry, windowReadinessMergeabilityRetry, "", "", "").Scan(&pulls, &seconds); err != nil {
		t.Fatalf("select readiness deadlines from 900 open pulls and 18,600 journal rows: %v", err)
	}
	if pulls != 900 || seconds != 0 {
		t.Fatalf("got %d deadlines with the earliest due in %g seconds, want 900 with one due now", pulls, seconds)
	}
	t.Logf("selected readiness deadlines for %d open pulls in %s", pulls, time.Since(started))
}

func TestReadinessBoundsBaseHistoryAndReachesRemainingPulls(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"idle", "full_sibling_batch", "refused_sibling", "timed_out_sibling", "last_second", "repeated_timeout"} {
		t.Run(name, func(t *testing.T) {
			checkReadinessHistoryContinuation(t, name)
		})
	}
}

func checkReadinessHistoryContinuation(t *testing.T, pressure string) {
	t.Helper()
	sharedDeadline := pressure == "timed_out_sibling" || pressure == "last_second" || pressure == "repeated_timeout"
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t, "acme/widgets", "acme/busy")
	seedWindowRepository(t, ctx, r.pool)
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		update pull_request_heads set state = 'merged' where repo = 'acme/widgets' and number = 7;
		update merge_window_repositories set base_moved_at = now() - interval '15 minutes'
			where repo = 'acme/widgets';
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, checked_at)
		select 'acme/widgets', n, 'head-' || n, 'branch-' || n, 'main', 'open', now() - interval '1 hour'
		from generate_series(1000, 1079) n;
		insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
		select 'acme/widgets', n, 'head-' || n, jsonb_build_object(
			'read_at', now() - interval '20 minutes' + n * interval '1 millisecond',
			'head', 'head-' || n, 'base_ref', 'main', 'base', 'old', 'review', 'APPROVED',
			'conflict', case when n = 1079 then 'UNKNOWN' else 'MERGEABLE' end,
			'mergeability_pending', n = 1079)
		from generate_series(1000, 1079) n;
		insert into merge_window_events (repo, number, head, kind, source, source_id, event_at, recorded_at)
		values ('acme/widgets', 0, 'base', 'main_push', 'github', 'base-push',
			now() - interval '15 minutes', now() - interval '15 minutes')`); err != nil {
		t.Fatal(err)
	}

	measure := func() (int, []int) {
		t.Helper()
		var checked int
		var due []int
		err := tx.QueryRow(ctx, windowReadinessDue+`
			select (select count(*) from first_pushes),
				coalesce(array_agg(number order by number) filter (where due_at <= statement_timestamp()), '{}')
			from due`, r.readiness, windowReadinessRetry, windowReadinessMergeabilityRetry, "", "", "").Scan(&checked, &due)
		if err != nil {
			t.Fatal(err)
		}
		return checked, due
	}
	checked, due := measure()
	if checked != 64 {
		t.Fatalf("journal checked %d distinct stale observations out of 80, want 64", checked)
	}
	if len(due) != 65 || !slices.Contains(due, 1000) || slices.Contains(due, 1078) || !slices.Contains(due, 1079) {
		t.Fatalf("expected the first 64 base checks and the independent pending mergeability retry, got %v", due)
	}

	if _, err := tx.Exec(ctx, `
		update pull_request_window_facts set github_readiness = jsonb_set(github_readiness, '{base}', '"base"')
		where repo = 'acme/widgets' and number between 1000 and 1063;
		update pull_request_window_facts set github_readiness = github_readiness - 'mergeability_pending'
		where repo = 'acme/widgets' and number = 1079;
		update merge_window_repositories set base_sha = 'new-base', base_moved_at = now() - interval '2 minutes'
		where repo = 'acme/widgets';
		insert into merge_window_events (repo, number, head, kind, source, source_id, event_at, recorded_at)
		values ('acme/widgets', 0, 'new-base', 'main_push', 'github', 'new-base-push',
			now() - interval '2 minutes', now() - interval '2 minutes')`); err != nil {
		t.Fatal(err)
	}
	if sharedDeadline {
		if _, err := tx.Exec(ctx, `
			update pull_request_window_facts set github_readiness = jsonb_set(github_readiness, '{base}', '"old"')
				where repo = 'acme/widgets' and number = 1000;
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, checked_at)
				values ('acme/widgets', 1080, 'head-1080', 'branch-1080', 'main', 'open', now());
			insert into pull_request_window_facts (repo, number, head_sha, github_readiness, github_readiness_fence)
				select repo, 1080, 'head-1080', jsonb_set(github_readiness, '{head}', '"head-1080"'),
					jsonb_build_object('head_repair_at', now(), 'head_repair_head', 'head-1080', 'head_repair_base_ref', 'main')
				from pull_request_window_facts where repo = 'acme/widgets' and number = 1000`); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	answer := func(number int, base string) {
		pull := windowTestPull(number, "main")
		pull["baseRef"] = map[string]any{"target": map[string]any{"oid": base}}
		pull["reviewDecision"], pull["mergeable"] = "APPROVED", "MERGEABLE"
		pull["potentialMergeCommit"] = map[string]any{"oid": fmt.Sprintf("merge-%d", number), "statusCheckRollup": nil,
			"parents": map[string]any{"nodes": []any{map[string]any{"oid": base}, map[string]any{"oid": fmt.Sprintf("head-%d", number)}}}}
		fake.direct[number] = pull
	}
	for number := 1064; number <= 1079; number++ {
		answer(number, "new-base")
	}
	if sharedDeadline {
		answer(1000, "new-base")
	}
	var siblingRequests, healthyRequests atomic.Int32
	if pressure != "idle" {
		pulls := 1
		if pressure == "full_sibling_batch" {
			pulls = 41
		}
		if _, err := r.pool.Exec(ctx, `
			insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ('acme/busy', 'main', 'base', '{}', now());
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, checked_at)
			select 'acme/busy', n, 'head-' || n, 'branch-' || n, 'main', 'open', now()
			from generate_series(5000, $1 + 4999) n;
			insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, verdict)
			select 'acme/busy', gen_random_uuid(), gen_random_uuid(), 'base',
				jsonb_agg(jsonb_build_object('number', n, 'head', 'head-' || n)), '[]', 'passed'
			from generate_series(5000, $1 + 4999) n`, pgx.QueryExecModeSimpleProtocol, pulls); err != nil {
			t.Fatal(err)
		}
		r.WithGitHubReadiness([]string{"acme/busy", "acme/widgets"}, nil)
		fake.readinessRepos["acme/busy"] = true
		for number := 5000; number < 5000+pulls; number++ {
			pull := windowTestPull(number, "main")
			pull["baseRef"] = map[string]any{"target": map[string]any{"oid": "base"}}
			pull["reviewDecision"], pull["mergeable"] = "APPROVED", "UNKNOWN"
			fake.direct[number] = pull
		}
		if sharedDeadline {
			answer(5000, "base")
		}
		var refuse atomic.Bool
		fake.beforeDirectOf = func(repo string) {
			switch repo {
			case "acme/busy":
				attempt := siblingRequests.Add(1)
				refuse.Store(pressure == "refused_sibling")
				switch {
				case pressure == "repeated_timeout", pressure == "timed_out_sibling" && attempt == 1:
					r.clock.(*clocktest.Fake).Advance(windowPassTimeout)
				case pressure == "last_second" && attempt == 1:
					r.clock.(*clocktest.Fake).Advance(windowPassTimeout - time.Second)
				}
			case "acme/widgets":
				if healthyRequests.Add(1) == 1 && pressure == "last_second" {
					r.clock.(*clocktest.Fake).Advance(time.Second)
				}
			}
		}
		fake.reply = func(w http.ResponseWriter, _, _ string) bool {
			if refuse.Swap(false) {
				w.WriteHeader(http.StatusForbidden)
				return true
			}
			return false
		}
	}
	var logs lockedBuffer
	r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	clock := startReadinessLoop(t, r, windowReadinessRepairLease, func(ctx context.Context, leases duty.Leases) {
		r.splitReadinessWake(ctx, leases, nil)
	})
	awaitLeaseLine(t, &logs, "dispatch duty: leased pass ran", windowReadinessRepairLease)
	continuation := func() time.Time {
		t.Helper()
		at := clock.AwaitArmed(t, "the unread history page", 1)[0]
		if want := clock.Now().Add(windowWakeGap); !at.Equal(want) {
			t.Fatalf("history continuation armed at %s, want %s", at, want)
		}
		return at
	}
	if pressure != "idle" && siblingRequests.Load() == 0 {
		t.Fatal("control: the sibling repository made no targeted request")
	}
	if pressure == "last_second" && healthyRequests.Load() != 1 {
		t.Fatalf("control: the healthy repository started %d requests before the deadline, want one", healthyRequests.Load())
	}
	fake.mu.Lock()
	for number, count := range fake.initialReads {
		if number == 1000 && pressure == "last_second" {
			continue
		}
		if number < 5000 && count != 0 {
			fake.mu.Unlock()
			t.Fatalf("first page made %d early reads for pull %d", count, number)
		}
	}
	fake.mu.Unlock()
	firstContinuation := continuation()
	waitForPass := func(want int) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("readiness pass %d to release its lease", want), func() (int, bool) {
			passes := 0
			for _, record := range loggedRecords(&logs) {
				if record["msg"] == "dispatch duty: leased pass ran" && record["lease"] == windowReadinessRepairLease {
					passes++
				}
			}
			return passes, passes == want
		})
	}
	clock.Set(firstContinuation)
	waitForPass(2)
	if sharedDeadline {
		var base string
		if err := r.pool.QueryRow(ctx, `select github_readiness->>'base' from pull_request_window_facts
			where repo = 'acme/widgets' and number = 1000`).Scan(&base); err != nil || base != "new-base" {
			t.Fatalf("the first pass after expiry skipped the due pull on the first page, base=%s err=%v", base, err)
		}
		clock.Set(continuation())
		waitForPass(3)
	}
	var updated int
	if err := r.pool.QueryRow(ctx, `select count(*) from pull_request_window_facts
		where repo = 'acme/widgets' and number between 1064 and 1079
			and github_readiness->>'base' = 'new-base'`).Scan(&updated); err != nil {
		t.Fatal(err)
	}
	if updated != 16 {
		t.Fatalf("after the continuation pass without a wake, stored the current base for %d of the next 16 pulls", updated)
	}
	armed := clock.AwaitArmed(t, "the first page's actual push deadline", 1)
	if wait := armed[0].Sub(clock.Now()); pressure != "full_sibling_batch" && (wait < 2*time.Minute || wait > 3*time.Minute) {
		t.Fatalf("after draining the pages the worker waits %s, want the first page's push deadline in two to three minutes", wait)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.listReads != 0 {
		t.Fatalf("history continuation made %d listings, want zero", fake.listReads)
	}
	if (pressure == "refused_sibling" || pressure == "repeated_timeout") && siblingRequests.Load() != 1 {
		t.Fatalf("failed sibling made %d requests before the healthy repository drained its history, want one", siblingRequests.Load())
	}
	for number := 1064; number <= 1079; number++ {
		if reads := fake.initialReads[number]; reads != 1 {
			t.Fatalf("pull %d had %d by-number reads, want one", number, reads)
		}
	}
	t.Logf("checked %d history keys, then repaired the next 16 pulls without an early read or listing", checked)
}
