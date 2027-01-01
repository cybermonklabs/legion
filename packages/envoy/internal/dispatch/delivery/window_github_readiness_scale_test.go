package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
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

func seedCensusHeads(t *testing.T, r *WindowReconcile, repo string, bases []string) {
	t.Helper()
	if _, err := r.pool.Exec(t.Context(), `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state)
		select $1, n, 'head-' || n, 'branch-' || n, base_ref, 'open'
		from unnest($2::text[]) with ordinality as p(base_ref, n)
		on conflict (repo, number) do update set base_ref=excluded.base_ref`, repo, bases); err != nil {
		t.Fatal(err)
	}
}

// TestTheOrdinaryCensusFitsItsBudget paces a census of eleven pages, confirms that it asks GitHub
// once for the queue, once for each page and once for the default branch's rules, with no request
// for a single pull request, and that it records no readiness coverage. A fault that needs more than
// 110 open pull requests is not caught here.
func TestTheOrdinaryCensusFitsItsBudget(t *testing.T) {
	t.Parallel()
	const pages, perPage = 11, 10
	const repo = "acme/widgets"
	ctx := t.Context()
	clock := censusPacingClock{clocktest.New(windowTestStart)}
	r, fake := newReadinessTestReconcileWithClock(t, clock)
	r.WithEveryPullRequest([]string{repo})
	fake.pullsPerPage = perPage
	fake.pulls = make([]map[string]any, 0, pages*perPage)
	bases := make([]string, 0, pages*perPage)
	for n := 1; n <= pages*perPage; n++ {
		branch := "main"
		if n%7 == 0 {
			branch = fmt.Sprintf("trunk-%d", n)
		}
		p := windowTestPull(n, branch)
		p["reviewDecision"], p["mergeable"] = "APPROVED", "MERGEABLE"
		if n%3 == 0 {
			p["reviewDecision"] = "REVIEW_REQUIRED"
		}
		bases = append(bases, branch)
		fake.pulls = append(fake.pulls, p)
	}
	seedCensusHeads(t, r, repo, bases)
	var queries, lists, ruleReads atomic.Int32
	fake.readinessQueryTime = func(_, query string) {
		queries.Add(1)
		if strings.Contains(query, "pullRequests(states:OPEN") {
			lists.Add(1)
			clock.Advance(5700 * time.Millisecond)
			return
		}
		clock.Advance(200 * time.Millisecond)
	}
	fake.readinessRuleTime = func(string) {
		ruleReads.Add(1)
		clock.Advance(500 * time.Millisecond)
	}
	start := clock.Now()
	err := r.Pass(ctx)
	elapsed := clock.Now().Sub(start)
	if err != nil || elapsed >= windowPassTimeout {
		t.Fatalf("ordinary census took %v (limit %v): %v", elapsed, windowPassTimeout, err)
	}
	if lists.Load() != pages || queries.Load() != pages+1 {
		t.Errorf("the census of %d pull requests on %d pages sent %d queries, %d of them lists; want one of the queue and one of each page",
			pages*perPage, pages, queries.Load(), lists.Load())
	}
	if ruleReads.Load() != 1 {
		t.Errorf("the census of %d pull requests read branch rules %d times, want once", pages*perPage, ruleReads.Load())
	}
	fake.mu.Lock()
	restReads := fake.restReadCount()
	fake.mu.Unlock()
	if restReads != 0 {
		t.Errorf("the census of %d pull requests read %d of them one by one over REST, want none", pages*perPage, restReads)
	}
	var facts int
	if err := r.pool.QueryRow(ctx, `select count(*) from pull_request_window_facts where repo = $1 and mergeable_read_at is not null`,
		repo).Scan(&facts); err != nil || facts != pages*perPage {
		t.Errorf("the census recorded %d/%d pull requests: %v", facts, pages*perPage, err)
	}
	read, err := ReadWindow(ctx, r.pool, repo)
	if err != nil || read.Repository == nil || read.Repository.GitHubReadinessCompleteAt != nil {
		t.Fatalf("ordinary census stamped readiness coverage: %+v, %v", read.Repository, err)
	}
}

// TestGitHubReadinessCensusFitsItsBudget paces the readiness census, confirms
// all subjects are covered and checks which candidates require full rollups.
func TestGitHubReadinessCensusFitsItsBudget(t *testing.T) {
	t.Parallel()
	const pulls, candidates = 1100, 578
	const candidateRefs, rejectedRefs = 80, 70
	const repo = "acme/widgets"
	ctx := t.Context()
	clock := censusPacingClock{clocktest.New(windowTestStart)}
	r, fake := newReadinessTestReconcileWithClock(t, clock)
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
	seedCensusHeads(t, r, repo, bases)
	seedWindowRepository(t, ctx, r.pool)
	if _, err := r.pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha)
		select repo, number, head_sha from pull_request_heads where repo = $1`, repo); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at, write_access)
		select repo, number, 'alice', number, 'APPROVED', head_sha, $2, true from pull_request_heads where repo = $1`, repo, windowTestStart); err != nil {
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
	err := r.sweepGitHubReadiness(ctx)
	elapsed := clock.Now().Sub(start)
	if err != nil || elapsed >= windowReadinessSweepTimeout ||
		max(windowReadinessSweepInterval, elapsed)+elapsed >= 15*time.Minute {
		t.Errorf("readiness census took %v (attempt bound %v; two healthy sweeps must fit 15 minutes): %v",
			elapsed, windowReadinessSweepTimeout, err)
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
	read, err := ReadWindow(ctx, r.pool, repo)
	if err != nil || read.Repository == nil || read.Repository.GitHubReadinessCompleteAt == nil {
		t.Fatalf("complete sweep did not stamp readiness coverage: %+v, %v", read.Repository, err)
	}
}

// TestGitHubReadinessReadOfALargeRepositoryCompletes paces a readiness read whose GitHub time, under
// its share (windowReadinessSweepShare), takes longer than windowReadinessSweepTimeout. So did each
// read of theorem-labs/agent-infra, 1,110 open pull requests, on 2027-01-01 (INFRA-8862): every
// try ended at that bound, the repository never got a completion, and the window gave way on every
// pull request. A read's bound grows with the open pull requests Dispatch holds of the repository,
// so this read of 400 completes.
func TestGitHubReadinessReadOfALargeRepositoryCompletes(t *testing.T) {
	t.Parallel()
	const pulls = 400
	const repo = "acme/widgets"
	ctx := t.Context()
	clock := censusPacingClock{clocktest.New(windowTestStart)}
	r, fake := newReadinessTestReconcileWithClock(t, clock)
	fake.pulls = make([]map[string]any, 0, pulls)
	bases := make([]string, 0, pulls)
	for n := 1; n <= pulls; n++ {
		p := windowTestPull(n, "main")
		p["baseRef"] = map[string]any{"target": map[string]any{"oid": "base"}}
		p["reviewDecision"], p["mergeable"] = "REVIEW_REQUIRED", "MERGEABLE"
		bases = append(bases, "main")
		fake.pulls = append(fake.pulls, p)
	}
	seedCensusHeads(t, r, repo, bases)
	seedWindowRepository(t, ctx, r.pool)
	if _, err := r.pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha)
		select repo, number, head_sha from pull_request_heads where repo = $1`, repo); err != nil {
		t.Fatal(err)
	}
	clearReadinessCoverage(t, r)
	var full, confirmations atomic.Int32
	fake.readinessQueryTime = func(_, query string) {
		switch {
		case strings.Contains(query, "pullRequests(states:OPEN") && strings.Contains(query, "potentialMergeCommit"):
			full.Add(1)
			clock.Advance(24 * time.Second)
		case strings.Contains(query, "pullRequests(states:OPEN"):
			confirmations.Add(1)
			clock.Advance(12 * time.Second)
		default:
			clock.Advance(200 * time.Millisecond)
		}
	}
	start := clock.Now()
	err := r.sweepGitHubReadiness(ctx)
	elapsed := clock.Now().Sub(start)
	if elapsed <= windowReadinessSweepTimeout {
		t.Fatalf("the read took %v, not longer than %v, so it shows nothing about a read past that bound", elapsed, windowReadinessSweepTimeout)
	}
	if err != nil {
		t.Fatalf("the read of %d open pull requests, %v under its share, did not complete: %v", pulls, elapsed, err)
	}
	if full.Load() != pulls/100 || confirmations.Load() != pulls/100 {
		t.Errorf("the read listed %d full and %d confirming pages, want %d of each", full.Load(), confirmations.Load(), pulls/100)
	}
	if readinessCoverage(t, r) == nil {
		t.Fatalf("the complete read of %d open pull requests recorded no readiness completion", pulls)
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

func TestGitHubReadinessDoesNotExpandTheOtherRepositoryCensus(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t, "acme/widgets", "acme/legacy")
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	seedWindowHead(t, ctx, r.pool, "acme/legacy", 7, "main")
	var ordinaryLists atomic.Int64
	fake.readinessQueryTime = func(repo, query string) {
		if repo != "acme/legacy" || !strings.Contains(query, "pullRequests(states:OPEN") {
			return
		}
		ordinaryLists.Add(1)
		if !strings.Contains(query, "first:100") || strings.Contains(query, "latestOpinionatedReviews") ||
			strings.Contains(query, "statusCheckRollup") || strings.Contains(query, "potentialMergeCommit") {
			t.Errorf("the repository outside readiness scope received an expanded census: %s", query)
		}
	}
	primeReadiness(t, r)
	if ordinaryLists.Load() == 0 {
		t.Fatal("the ordinary census never read the repository outside readiness scope")
	}
	var ready, legacy int
	if err := r.pool.QueryRow(ctx, `select count(*) filter (where repo='acme/widgets'),
		count(*) filter (where repo='acme/legacy') from pull_request_window_facts
		where github_readiness is not null`).Scan(&ready, &legacy); err != nil || ready != 1 || legacy != 0 {
		t.Fatalf("facts from configured and legacy repos = %d and %d, want 1 and 0: %v", ready, legacy, err)
	}
}

// TestGitHubReadinessSweepScheduleKeepsOnlyCompleteCoverage advances the
// schedule through incomplete, complete and then incomplete observations.
func TestGitHubReadinessSweepScheduleKeepsOnlyCompleteCoverage(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const repo = "acme/widgets"
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	clearReadinessCoverage(t, r)
	r.WithEventFeed(CaughtUpWindowEventFeed())
	run := startWindowRun(t, r, nil)
	first := windowTestStart.Add(windowReadinessSweepInterval)
	boot := awaitReadinessCoverage(t, r)
	run.clock.AwaitArmedAt(t, "first independent sweep", first)
	waitForSweep := func(at time.Time) *time.Time {
		t.Helper()
		run.clock.Set(at)
		testwait.Until(t, "the scheduled readiness lease completed", func() (any, bool) {
			served, err := duty.PeriodServed(ctx, r.pool, windowReadinessSweepLease, at, windowReadinessSweepInterval)
			return err, served && err == nil
		})
		var coverage *time.Time
		if err := r.pool.QueryRow(ctx, `select github_readiness_complete_at from merge_window_repositories
			where repo=$1`, repo).Scan(&coverage); err != nil {
			t.Fatal(err)
		}
		return coverage
	}
	fake.mu.Lock()
	fake.omitDirect = map[int]bool{7: true}
	fake.mu.Unlock()
	if got := waitForSweep(first); got == nil || !got.Equal(boot) {
		t.Fatalf("a sweep with a missing alias replaced coverage %v with %v", boot, got)
	}
	fake.mu.Lock()
	delete(fake.omitDirect, 7)
	fake.mu.Unlock()
	second := first.Add(windowReadinessSweepInterval)
	covered := waitForSweep(second)
	if covered == nil || !covered.After(boot) {
		t.Fatalf("the complete scheduled sweep recorded coverage %v, want one after %v", covered, boot)
	}
	fake.mu.Lock()
	fake.omitDirect[7] = true
	fake.mu.Unlock()
	if got := waitForSweep(second.Add(windowReadinessSweepInterval)); got == nil || !got.Equal(*covered) {
		t.Fatalf("the next incomplete sweep replaced coverage %v with %v", covered, got)
	}
}

func readinessCoverage(t *testing.T, r *WindowReconcile) *time.Time {
	t.Helper()
	var coverage *time.Time
	if err := r.pool.QueryRow(t.Context(), `select github_readiness_complete_at from merge_window_repositories
		where repo = 'acme/widgets'`).Scan(&coverage); err != nil {
		t.Fatal(err)
	}
	return coverage
}

func clearReadinessCoverage(t *testing.T, r *WindowReconcile) {
	t.Helper()
	if _, err := r.pool.Exec(t.Context(), `update merge_window_repositories set github_readiness_complete_at = null
		where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
}

func awaitReadinessCoverage(t *testing.T, r *WindowReconcile) time.Time {
	t.Helper()
	var coverage time.Time
	testwait.Until(t, "readiness coverage from a complete read", func() (any, bool) {
		got := readinessCoverage(t, r)
		if got != nil {
			coverage = *got
		}
		return got, got != nil
	})
	return coverage
}

func seedReadinessCoverage(t *testing.T, r *WindowReconcile) time.Time {
	t.Helper()
	var seeded time.Time
	if err := r.pool.QueryRow(t.Context(), `update merge_window_repositories
		set github_readiness_complete_at = clock_timestamp() - interval '1 hour'
		where repo = 'acme/widgets' returning github_readiness_complete_at`).Scan(&seeded); err != nil {
		t.Fatal(err)
	}
	return seeded
}

func readinessCoverageRenewed(t *testing.T, r *WindowReconcile, seeded time.Time) bool {
	t.Helper()
	got := readinessCoverage(t, r)
	return got != nil && got.After(seeded)
}

func TestTheFirstReadinessReadRunsAtStart(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	clearReadinessCoverage(t, r)
	run := startWindowRun(t, r, nil)
	awaitReadinessCoverage(t, r)
	run.clock.AwaitArmedAt(t, "the sweep one interval after the read at start", windowTestStart.Add(windowReadinessSweepInterval))
}

func TestAFailedReadinessReadAtStartIsTriedAgainWithDoublingWaits(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	clearReadinessCoverage(t, r)
	fake.mu.Lock()
	fake.failListOf = "acme/widgets"
	fake.mu.Unlock()
	run := startWindowRun(t, r, nil)
	run.next(t, "the loop's wait after its failed boot pass, whose one-second limits are due with the first retry")
	at := windowTestStart
	for _, wait := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second,
		32 * time.Second, 64 * time.Second, 128 * time.Second, 256 * time.Second, 5 * time.Minute, 5 * time.Minute} {
		at = at.Add(wait)
		run.clock.AwaitArmedAt(t, fmt.Sprintf("the retry %s after a failed read", wait), at)
		if got := readinessCoverage(t, r); got != nil {
			t.Fatalf("a failed read recorded coverage %v", got)
		}
		run.clock.Set(at)
	}
	fake.mu.Lock()
	fake.failListOf = ""
	fake.mu.Unlock()
	at = at.Add(5 * time.Minute)
	run.clock.AwaitArmedAt(t, "the retry after the last failed read", at)
	run.clock.Set(at)
	awaitReadinessCoverage(t, r)
	run.clock.AwaitArmedAt(t, "the sweep one interval after the read that completed", at.Add(windowReadinessSweepInterval))
}

func holdWindowLeaseElsewhere(t *testing.T, r *WindowReconcile, lease string) (release func()) {
	t.Helper()
	sibling, err := pgx.ConnectConfig(t.Context(), r.pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sibling.Close(context.Background()) })
	if _, err := sibling.Exec(t.Context(), `select pg_advisory_lock($1, hashtext($2))`, advisorystore.LeaseNamespace, lease); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if _, err := sibling.Exec(t.Context(), `select pg_advisory_unlock($1, hashtext($2))`, advisorystore.LeaseNamespace, lease); err != nil {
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
	first := windowTestStart.Add(windowReadinessSweepInterval)
	clock := startReadinessLoop(t, r, windowReadinessSweepLease, func(ctx context.Context, leases duty.Leases) {
		go r.runGitHubReadinessSweep(ctx, leases, first)
	})
	clock.AwaitArmedAt(t, "the first sweep", first)
	clock.Set(first)
	awaitLeaseLine(t, &buffer, "dispatch duty: leased pass skipped", windowReadinessSweepLease)
	if covered() {
		t.Fatal("a sweep covered the repository while the sibling held its lease")
	}
	release()
	second := first.Add(windowReadinessSweepInterval)
	clock.AwaitArmedAt(t, "the sweep after the skipped one", second)
	clock.Set(second)
	awaitLeaseLine(t, &buffer, "dispatch duty: leased pass ran", windowReadinessSweepLease)
	if !covered() {
		t.Fatal("the sweep that took the free lease did not cover the repository")
	}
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

// TestTheFirstReadinessReadCoversARepositoryBesideAnUnansweredPullRequest: the first read of a
// repository's GitHub readiness that lists every open pull request records the repository's
// coverage though GitHub's answer leaves out #7, and still returns incomplete. The window is then
// read, and #7, with no observation, is unread on its own: one pull request's missing fact does
// not keep every pull request of the repository "GitHub not read yet".
//
// Fails where only a read of every pull request records the first coverage.
func TestTheFirstReadinessReadCoversARepositoryBesideAnUnansweredPullRequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	clearReadinessCoverage(t, r)
	fake.mu.Lock()
	fake.omitDirect = map[int]bool{7: true}
	fake.mu.Unlock()
	if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) {
		t.Fatalf("the read without #7 ended with %v, want it incomplete", err)
	}
	if got := readinessCoverage(t, r); got == nil {
		t.Fatal("the first read that listed every open pull request recorded no coverage")
	}
	s, err := NewAttributor().LoadEveryWindowSnapshot(ctx, r.pool, "acme/widgets", windowSnapshotNow(t, ctx, r.pool))
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 7 })
	if s.Unread == "GitHub not read yet" || i < 0 || s.PullRequests[i].GitHubReadiness != nil {
		t.Fatalf("the window after the first read is unread %q with pull requests %+v; want it read, and #7 with no observation", s.Unread, s.PullRequests)
	}
}

// TestTheFirstReadinessReadLeavesAnUnansweredPullRequestsOlderObservationUnread: an earlier read
// left #7 with an observation that reads it ready, at the head and the base it still has. The first
// read that lists every open pull request leaves #7 out of GitHub's answer and records the
// repository's coverage. #7 is then unread on its own, as no read of this coverage answered it, and
// #8, which the read answered, is judged ready.
//
// Fails where the first coverage keeps the observation of a pull request the read did not answer:
// the window reads #7 ready from the earlier read.
func TestTheFirstReadinessReadLeavesAnUnansweredPullRequestsOlderObservationUnread(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	sibling := readinessTestPull("MERGEABLE", "base")
	sibling["number"], sibling["headRefOid"], sibling["headRefName"] = 8, "head-8", "branch-8"
	sibling["potentialMergeCommit"] = map[string]any{"oid": "merge-8", "statusCheckRollup": nil,
		"parents": map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": "head-8"}}}}
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base"), sibling}
	fake.readinessBranchRules = []any{map[string]any{"type": "pull_request", "parameters": map[string]any{"required_approving_review_count": 1}}}
	seedWindowHead(t, ctx, r.pool, "acme/widgets", 8, "main")
	primeReadiness(t, r)
	verdicts := func() (string, map[int]mergewindow.Readiness) {
		t.Helper()
		s, err := NewAttributor().LoadEveryWindowSnapshot(ctx, r.pool, "acme/widgets", windowSnapshotNow(t, ctx, r.pool))
		if err != nil {
			t.Fatal(err)
		}
		got := map[int]mergewindow.Readiness{}
		for _, p := range s.PullRequests {
			got[p.Number] = mergewindow.GitHubAdmission(p, s.BaseSHA, mergewindow.AdmissionProducer{}, mergewindow.BranchRulesAdmission)
		}
		return s.Unread, got
	}
	if unread, got := verdicts(); unread != "" || !got[7].Ready || !got[8].Ready {
		t.Fatalf("control: after a complete read the window is unread %q with verdicts %+v; want #7 and #8 ready", unread, got)
	}
	clearReadinessCoverage(t, r)
	fake.mu.Lock()
	fake.omitDirect = map[int]bool{7: true}
	fake.mu.Unlock()
	if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) {
		t.Fatalf("the read without #7 ended with %v, want it incomplete", err)
	}
	if got := readinessCoverage(t, r); got == nil {
		t.Fatal("the first read that listed every open pull request recorded no coverage")
	}
	unread, got := verdicts()
	if unread != "" || !got[8].Ready {
		t.Errorf("after the first read the window is unread %q and #8 is %+v; want the window read and #8 ready", unread, got[8])
	}
	if seven, ok := got[7]; !ok || seven.Ready || seven.Unread == "" {
		t.Errorf("after the first read left #7 out, #7 is %+v (in the window: %t); want it unread on its own, not ready from the earlier read", seven, ok)
	}
}

// TestTheReadinessReadAtStartEndsOnceEveryRepositoryIsCovered: an incomplete read at start, where
// each readiness repository already holds coverage, hands over to the sweep's schedule and its
// lease instead of reading every repository again: a pull request GitHub leaves out of each answer
// would otherwise keep each replica reading them all, for as long as it stays out.
//
// Fails where the read at start ends only after a complete read.
func TestTheReadinessReadAtStartEndsOnceEveryRepositoryIsCovered(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := r.sweepGitHubReadiness(t.Context()); err != nil {
		t.Fatalf("control: the complete read: %v", err)
	}
	fake.mu.Lock()
	fake.omitDirect = map[int]bool{7: true}
	fake.mu.Unlock()
	ended := make(chan struct{})
	startReadinessLoop(t, r, windowReadinessSweepLease, func(ctx context.Context, leases duty.Leases) {
		go func() {
			defer close(ended)
			r.readGitHubReadinessAtStart(ctx, leases)
		}()
	})
	testwait.Eventually(t, "the end of the read at start", func() bool {
		select {
		case <-ended:
			return true
		default:
			return false
		}
	})
}

func TestTheReadinessReadAtStartIsTriedAgainAfterGrowingWaits(t *testing.T) {
	t.Parallel()
	r, _ := newReadinessTestReconcile(t)
	holdWindowLeaseElsewhere(t, r, windowReadinessSweepLease)
	ended := make(chan struct{})
	var stop context.CancelFunc
	clock := startReadinessLoop(t, r, windowReadinessSweepLease, func(ctx context.Context, leases duty.Leases) {
		ctx, stop = context.WithCancel(ctx)
		go func() {
			defer close(ended)
			r.readGitHubReadinessAtStart(ctx, leases)
		}()
	})
	want := []time.Duration{
		time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, 64 * time.Second,
		128 * time.Second, 256 * time.Second, 5 * time.Minute, 5 * time.Minute,
	}
	var got []time.Duration
	for range want {
		next := clock.AwaitArmed(t, "the wait before the next read at start", 1)[0]
		got = append(got, next.Sub(clock.Now()))
		clock.Set(next)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the waits after failed reads in a row = %v, want %v", got, want)
	}
	clock.AwaitArmed(t, "the wait that the end of the context cuts short", 1)
	stop()
	testwait.Receive(t, "the end of the read at start", ended)
}
