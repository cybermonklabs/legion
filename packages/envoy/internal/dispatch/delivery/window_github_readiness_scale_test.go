package delivery

import (
	"context"
	"errors"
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
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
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
	read, err := readWindowOf(ctx, r.pool, repo)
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
	read, err := readWindowOf(ctx, r.pool, repo)
	if err != nil || read.Repository == nil || read.Repository.GitHubReadinessCompleteAt == nil {
		t.Fatalf("complete sweep did not stamp readiness coverage: %+v, %v", read.Repository, err)
	}
}

// TestGitHubReadinessReadOfALargeRepositoryCompletes paces a readiness read whose GitHub time, under
// its share (windowReadinessSweepShare), takes longer than windowReadinessSweepTimeout, as a read of
// 1,110 open pull requests does. A read that ends at that bound gives its repository no completion,
// and the window gives way on every pull request. A read's bound grows with the open pull requests
// Dispatch holds of the repository, so this read of 400 completes.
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

// TestGitHubReadinessReadCompletesAtProductionSizeThroughChurn measures a readiness read at
// production size, with pull requests opening while it confirms its full read: each read renews its
// repository's completion within its bound (readinessSweepTimeout: 6m30 and 0.5 s for each open pull
// request Dispatch holds). The cases hold 700 and 1,100 open pull requests, with about three pull
// requests opening or closing each minute. A read takes about 0.37 s of wall time for each open pull
// request under its share (710 in 4m20s) and about 0.06 s for each in a confirming read; the share's
// pacing makes wall time about 3.3 times GitHub's time. Here GitHub answers each page of the full
// read in 11.1 s and each page of a confirming read in 1.8 s, 37 s and 6 s of wall time, and a pull
// request opens every 20 s, so every confirming list sees the open count move. In
// "agent_infra_slow_github" GitHub answers each confirming page in 6 s, 20 s of wall time: the bound
// ends the third confirming list, and the read still renews the completion. #9999, open in Dispatch
// with an earlier ready observation and named by no list, is made unread in each case.
//
// Fails where a read of this size and churn ends without renewing a completion the repository
// already has.
func TestGitHubReadinessReadCompletesAtProductionSizeThroughChurn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		pulls               int
		fullPage, confirmed time.Duration
		bounded             bool
	}{
		{"legion", 700, 11100 * time.Millisecond, 1800 * time.Millisecond, false},
		{"agent_infra", 1100, 11100 * time.Millisecond, 1800 * time.Millisecond, false},
		{"agent_infra_slow_github", 1100, 11100 * time.Millisecond, 6 * time.Second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const repo = "acme/widgets"
			ctx := t.Context()
			clock := censusPacingClock{clocktest.New(windowTestStart)}
			r, fake := newReadinessTestReconcileWithClock(t, clock)
			fake.pulls = make([]map[string]any, 0, tc.pulls+64)
			bases := make([]string, 0, tc.pulls)
			for n := 1; n <= tc.pulls; n++ {
				fake.pulls = append(fake.pulls, readinessCensusTestPull(n))
				bases = append(bases, "main")
			}
			seedCensusHeads(t, r, repo, bases)
			seedWindowRepository(t, ctx, r.pool)
			seedWindowHead(t, ctx, r.pool, repo, 9999, "main")
			if _, err := r.pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha)
				select repo, number, head_sha from pull_request_heads where repo = $1 and number <> 9999`, repo); err != nil {
				t.Fatal(err)
			}
			if _, err := r.pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
				values ($1, 9999, 'head-9999', jsonb_build_object('head', 'head-9999', 'base_ref', 'main', 'base', 'base',
					'review', 'APPROVED', 'conflict', 'MERGEABLE', 'rules', null, 'head_checks', null, 'merge_checks', null,
					'read_at', $2::timestamptz))`, repo, windowTestStart.Add(-24*time.Hour)); err != nil {
				t.Fatal(err)
			}
			seeded := seedReadinessCoverage(t, r)
			bound := r.readinessSweepTimeout(ctx, repo)
			start := clock.Now()
			next, lastOpen := tc.pulls+1, start
			fake.readinessQueryTime = func(_, query string) {
				if !strings.Contains(query, "pullRequests(states:OPEN") {
					clock.Advance(200 * time.Millisecond)
					return
				}
				fake.mu.Lock()
				for ; clock.Now().Sub(lastOpen) >= 20*time.Second; lastOpen = lastOpen.Add(20 * time.Second) {
					p := readinessCensusTestPull(next)
					fake.pulls = append(fake.pulls, p)
					fake.direct[next] = p
					fake.rest[next] = windowRESTPullAt(next, "the work", "main", fmt.Sprintf("head-%d", next))
					next++
				}
				fake.mu.Unlock()
				if strings.Contains(query, "potentialMergeCommit") {
					clock.Advance(tc.fullPage)
				} else {
					clock.Advance(tc.confirmed)
				}
			}
			err := r.sweepGitHubReadiness(ctx)
			elapsed := clock.Now().Sub(start)
			fake.mu.Lock()
			opened := next - tc.pulls - 1
			fake.mu.Unlock()
			t.Logf("%s: a read of %d open pull requests, %d opened during it, took %v against its bound of %v (6m30 alone: %v): %v",
				tc.name, tc.pulls, opened, elapsed, bound, windowReadinessSweepTimeout, err)
			if !errors.Is(err, errReadinessIncomplete) {
				t.Errorf("the read ended with %v, want it incomplete, as the open pull requests moved during every confirming list", err)
			}
			if ended := errors.Is(err, context.DeadlineExceeded); ended != tc.bounded || ended != (elapsed >= bound) {
				t.Errorf("the read took %v of its %v bound and ended at it: %t; want it to end at its bound only where GitHub is slow", elapsed, bound, ended)
			}
			if !readinessCoverageRenewed(t, r, seeded) {
				t.Fatalf("the read left the completion clock at %v, want one after %v", readinessCoverage(t, r), seeded)
			}
			var read, readOpened int
			var unread bool
			if err := r.pool.QueryRow(ctx, `select
				count(*) filter (where number <= $2 and github_readiness->>'head' = 'head-' || number and github_readiness->>'review' <> ''),
				count(*) filter (where number > $2 and number < 9999 and github_readiness->>'head' = 'head-' || number),
				bool_or(number = 9999 and github_readiness->>'review' = '' and github_readiness_invalidated_at is not null)
				from pull_request_window_facts where repo = $1`, repo, tc.pulls).Scan(&read, &readOpened, &unread); err != nil {
				t.Fatal(err)
			}
			if read != tc.pulls {
				t.Errorf("the read recorded %d of the %d open pull requests at their heads", read, tc.pulls)
			}
			if !tc.bounded && readOpened != opened {
				t.Errorf("the read recorded %d of the %d pull requests that opened during it", readOpened, opened)
			}
			if !unread {
				t.Error("#9999, which no list named, kept its earlier ready observation")
			}
		})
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

// TestGitHubReadinessBackstopRenewsCoverageEachRead lists through a read that GitHub answers
// without #7, a read that answers it, and another without it. Each read renews the repository's
// completion, and a read without #7 makes #7's earlier facts unread.
//
// Fails where a read that leaves a pull request out renews no completion, as then a repository of
// hundreds of open pull requests, one of which some read always leaves out, keeps the completion of
// its first read for good.
func TestGitHubReadinessBackstopRenewsCoverageEachRead(t *testing.T) {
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
	waitForSweep := func(n int) (*time.Time, string) {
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
		var review string
		if err := r.pool.QueryRow(ctx, `select w.github_readiness_complete_at, coalesce(f.github_readiness->>'review', '')
			from merge_window_repositories w left join pull_request_window_facts f on f.repo = w.repo and f.number = 7
			where w.repo = $1`, repo).Scan(&coverage, &review); err != nil {
			t.Fatal(err)
		}
		return coverage, review
	}
	fake.mu.Lock()
	fake.omitDirect = map[int]bool{7: true}
	fake.mu.Unlock()
	wake := make(chan struct{}, 1)
	clock := startReadinessLoop(t, r, windowReadinessSweepLease, func(ctx context.Context, leases duty.Leases) {
		go r.runGitHubReadinessSweep(ctx, leases, wake)
	})
	left, review := waitForSweep(1)
	if left == nil || review != "" {
		t.Fatalf("the first census, which GitHub answered without #7, recorded coverage %v and #7's review %q; want coverage and #7 unread", left, review)
	}
	listAgain := func(n int) (*time.Time, string) {
		t.Helper()
		if _, err := r.pool.Exec(ctx, `update merge_window_repositories
			set github_readiness_complete_at = github_readiness_complete_at - $2::interval,
				github_readiness_retry_at = null
			where repo = $1`, repo, windowReadinessRetry); err != nil {
			t.Fatal(err)
		}
		if err := recordWindowGap(ctx, r.pool, repo, "a gap that owes another listing"); err != nil {
			t.Fatal(err)
		}
		clock.Advance(2 * windowWakeGap)
		wake <- struct{}{}
		return waitForSweep(n)
	}
	fake.mu.Lock()
	delete(fake.omitDirect, 7)
	fake.mu.Unlock()
	covered, review := listAgain(2)
	if covered == nil || !covered.After(*left) || review != "APPROVED" {
		t.Fatalf("the complete census recorded coverage %v and #7's review %q, want coverage after %v and #7 approved", covered, review, left)
	}
	fake.mu.Lock()
	fake.omitDirect[7] = true
	fake.mu.Unlock()
	if got, review := listAgain(3); got == nil || !got.After(*covered) || review != "" {
		t.Fatalf("the next census without #7 left coverage %v at %v and #7's review %q; want it renewed and #7 unread", covered, got, review)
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

// TestAReadinessReadAtStartTriesAgainWhenACoveredRepositoryIsDue: at start GitHub fails each list
// of acme/widgets, which holds no coverage, and answers acme/other, which then holds coverage. The
// waits between the tries double. At the ninth try GitHub holds the read of acme/widgets for six
// minutes before it fails it, so its own due time has passed when it fails; acme/other reads again
// five minutes into that try, and is next due five minutes later. The wait the failure earns, 256
// seconds, would end after acme/other is due: the read at start tries again when acme/other is due,
// four minutes after the failure.
//
// Fails where the read at start waits its whole doubled wait, which delays the read of a
// repository that reads fine for as long as another repository keeps failing, or where the
// failing repository's own past due time shortens the wait, which tries it again at once.
func TestAReadinessReadAtStartTriesAgainWhenACoveredRepositoryIsDue(t *testing.T) {
	t.Parallel()
	const failing, covered = "acme/widgets", "acme/other"
	r, fake := newWindowTestReconcileWithClock(t, &windowTestCI{}, clocktest.New(windowTestStart), failing, covered)
	onInstallationTwo(t, r, fake)
	r.WithGitHubReadiness([]string{failing, covered}, nil)
	r.readinessUnrepaired.Store(true)
	fake.readinessRepos = map[string]bool{failing: true, covered: true}
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	clearReadinessCoverage(t, r)
	var logs lockedBuffer
	r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	var holdNext atomic.Bool
	held, release := make(chan struct{}, 1), make(chan struct{})
	answer := sync.OnceFunc(func() { close(release) })
	defer answer()
	fake.mu.Lock()
	fake.failListOf = failing
	fake.beforeQueueOf = func(ctx context.Context, repo string) {
		if repo != failing || !holdNext.CompareAndSwap(true, false) {
			return
		}
		held <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	fake.mu.Unlock()
	clock := startReadinessLoop(t, r, windowReadinessSweepLease, func(ctx context.Context, leases duty.Leases) {
		go r.readGitHubReadinessAtStart(ctx, leases, leases)
	})
	at := windowTestStart
	waits := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, 64 * time.Second, 128 * time.Second}
	for i, wait := range waits {
		at = at.Add(wait)
		clock.AwaitArmedAt(t, fmt.Sprintf("the try %s after a failed read", wait), at)
		holdNext.Store(i == len(waits)-1)
		clock.Set(at)
	}
	testwait.Receive(t, "GitHub holding the read of "+failing+" at the ninth try", held)
	completeReads := func() int {
		return len(slices.DeleteFunc(loggedRecords(&logs), func(record map[string]any) bool {
			return record["msg"] != "dispatch: merge window readiness census" || record["repo"] != covered || record["complete"] != true
		}))
	}
	reads := testwait.Until(t, "the ninth complete read of "+covered, func() (int, bool) {
		n := completeReads()
		return n, n == len(waits)+1
	})
	repeat := at.Add(windowReadinessSweepInterval)
	clock.AwaitArmedAt(t, "the second read of "+covered+" in the ninth try", repeat)
	clock.Set(repeat)
	testwait.Until(t, "the second read of "+covered+" in the ninth try", func() (int, bool) {
		n := completeReads()
		return n, n == reads+1
	})
	backdateReadinessCensus(t, r, covered, time.Hour)
	failed := at.Add(6 * time.Minute)
	clock.Set(failed)
	answer()
	tries := testwait.Until(t, "the ninth failed try and its wait", func() ([]map[string]any, bool) {
		tries := slices.DeleteFunc(loggedRecords(&logs), func(record map[string]any) bool {
			return record["msg"] != "dispatch: merge window readiness read at start"
		})
		return tries, len(tries) >= len(waits)+1
	})
	due := repeat.Add(windowReadinessSweepInterval)
	if got, want := tries[len(waits)]["retry_in"], float64(due.Sub(failed)); got != want {
		t.Fatalf("the ninth failed try waits %v ns; want %v ns, until %s is due at %v", got, want, covered, due)
	}
	clock.AwaitArmedAt(t, "the tenth try when "+covered+" is due", due)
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

// TestAReadinessSweepASiblingHoldsRunsOnceTheLeaseIsFree: a sibling holds the sweep's lease at the
// first sweep. The sweep that the lease refused tries again after the wake gap, jittered by at
// most a tenth, not five minutes after the refusal, and once the sibling has given the lease back
// it reads.
//
// Fails where a refused sweep waits longer than the jittered wake gap, as five minutes from its
// refusal, which leaves the repository unread long after the sibling has ended.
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
	retry := clock.AwaitArmed(t, "the retry after the skipped lease", 1)[0]
	if delay := retry.Sub(clock.Now()); delay < windowWakeGap || delay >= windowWakeGap+windowWakeGap/10 {
		t.Fatalf("the sweep that the lease refused tries again after %s; want the %s wake gap, jittered by less than a tenth", delay, windowWakeGap)
	}
	clock.Set(retry)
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
	if delay := retry.Sub(clock.Now()); delay < pushCensusBound-time.Second || delay > pushCensusBound {
		t.Fatalf("the sibling armed a %s retry for the charged census, want five minutes", delay)
	}
	fake.mu.Lock()
	delete(fake.omitDirect, 7)
	fake.mu.Unlock()
	if _, err := first.pool.Exec(ctx, `update merge_window_repositories
		set github_readiness_retry_at = clock_timestamp(),
			github_readiness_complete_at = github_readiness_complete_at - $2::interval
		where repo = $1`, repo, windowReadinessRetry); err != nil {
		t.Fatal(err)
	}
	if err := recordWindowGap(ctx, first.pool, repo, "a gap that owes the retried listing"); err != nil {
		t.Fatal(err)
	}
	clock.Set(retry)
	testwait.Until(t, "the sibling to complete the census at its deadline", func() (any, bool) {
		var completed bool
		err := first.pool.QueryRow(ctx, `select github_readiness_retry_at is null
			from merge_window_repositories where repo = $1`, repo).Scan(&completed)
		return err, err == nil && completed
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
	if _, err := r.pool.Exec(ctx, `update merge_window_repositories
		set github_readiness_complete_at = github_readiness_complete_at - $1::interval,
			github_readiness_empty_at = github_readiness_empty_at - $1::interval
		where repo = 'acme/widgets'`, windowReadinessRetry); err != nil {
		t.Fatal(err)
	}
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
		insert into pull_request_window_facts (repo, number, head_sha, github_readiness_invalidated_at, github_readiness)
		select 'acme/widgets', n, 'head-' || n, now(),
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
		r.readiness, windowReadinessRetry, windowReadinessRefusedRetry, windowColdReadAge).Scan(&pulls, &seconds); err != nil {
		t.Fatalf("select readiness deadlines from 900 open pulls and 18,600 journal rows: %v", err)
	}
	if pulls != 900 || seconds != 0 {
		t.Fatalf("got %d deadlines with the earliest due in %g seconds, want 900 with one due now", pulls, seconds)
	}
	t.Logf("selected readiness deadlines for %d open pulls in %s", pulls, time.Since(started))
}

func TestReadinessContinuesAfterABusyRepository(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"idle", "full_sibling_batch", "refused_sibling", "timed_out_sibling", "last_second", "repeated_timeout", "busy_sibling_after_timeout"} {
		t.Run(name, func(t *testing.T) {
			checkReadinessBatchContinuation(t, name)
		})
	}
}

func TestReadinessResumesExhaustedRepositoryAfterIdleSibling(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t, "acme/widgets", "acme/zeta")
	seedWindowRepository(t, ctx, r.pool)
	seedDueReadinessPulls(t, r, fake, 7, 7)
	r.WithGitHubReadiness([]string{"acme/widgets", "acme/zeta"}, nil)
	var calls atomic.Int32
	var workerClock *clocktest.Fake
	fake.beforeDirectOf = func(repo string) {
		if repo == "acme/widgets" && calls.Add(1) == 1 {
			workerClock.Advance(windowPassTimeout + 3*time.Second)
		}
	}
	var logs lockedBuffer
	r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	clock := startReadinessLoop(t, r, windowReadinessRepairLease, func(ctx context.Context, leases duty.Leases) {
		workerClock = r.clock.(*clocktest.Fake)
		r.clock = censusPacingClock{workerClock}
		r.splitReadinessWake(ctx, leases, nil)
	})
	awaitLeaseLine(t, &logs, "dispatch duty: leased pass ran", windowReadinessRepairLease)
	if calls.Load() != 1 || scaleReadinessStored(t, r, 7) {
		t.Fatal("control: the first request must use the pass budget and leave the pull unread")
	}
	idlePass := clock.AwaitArmed(t, "the turn for the idle sibling", 1)[0]
	clock.Set(idlePass)
	testwait.Until(t, "the idle sibling's pass to release its lease", func() (int, bool) {
		runs := 0
		for _, record := range loggedRecords(&logs) {
			if record["msg"] == "dispatch duty: leased pass ran" && record["lease"] == windowReadinessRepairLease {
				runs++
			}
		}
		return runs, runs >= 2
	})
	if got := calls.Load(); got != 1 {
		t.Fatalf("the exhausted repository used the idle sibling's turn: %d requests", got)
	}
	resume := clock.AwaitArmed(t, "the next pass for the exhausted repository", 1)[0]
	if delay := resume.Sub(clock.Now()); delay != windowWakeGap {
		t.Fatalf("an exhausted repository waited %s after its idle sibling's pass, want the %s wake gap", delay, windowWakeGap)
	}
	clock.Set(resume)
	testwait.Until(t, "the exhausted repository to finish its next read", func() (bool, bool) {
		stored := scaleReadinessStored(t, r, 7)
		return stored, stored
	})
	if got := calls.Load(); got != 2 {
		t.Fatalf("the exhausted repository sent %d requests, want the interrupted request and one retry", got)
	}
}

// TestReadinessRepairContinuationAfterASpentBudgetKeepsItsBound: each by-number read moves the
// repair's clock past its pass budget (windowPassTimeout), so each repair pass spends its budget.
// The repository owes more pull requests than an hour of passes can read, so each such pass leaves
// work owed, which the test checks before it measures each continuation. A pass that spent its
// budget continues after the wake gap, a limit on a failure path: its next pass starts once the
// budget's four minutes and the gap have passed since the pass before it began. So, counted from
// the worker's start and with no other wake, the installation's one repair worker starts at most
// 14 such continuations in that hour (one hour over four minutes and two seconds); a rolling hour
// can hold one more.
//
// Fails where a pass that spent its budget continues sooner than the wake gap after it ends, or
// where more than one continuation follows each four minutes of reads.
func TestReadinessRepairContinuationAfterASpentBudgetKeepsItsBound(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	seedWindowRepository(t, ctx, r.pool)
	last := 7 + 16*windowRepairReads
	seedDueReadinessPulls(t, r, fake, 7, last)
	var mu sync.Mutex
	var starts []time.Time
	var workerClock *clocktest.Fake
	fake.beforeDirectOf = func(string) {
		mu.Lock()
		starts = append(starts, workerClock.Now())
		mu.Unlock()
		workerClock.Advance(windowPassTimeout + time.Second)
	}
	reads := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(starts)
	}
	var logs lockedBuffer
	r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	passes := func() int {
		return len(slices.DeleteFunc(loggedRecords(&logs), func(record map[string]any) bool {
			return record["msg"] != "dispatch duty: leased pass ran" || record["lease"] != windowReadinessRepairLease
		}))
	}
	clock := startReadinessLoop(t, r, windowReadinessRepairLease, func(ctx context.Context, leases duty.Leases) {
		workerClock = r.clock.(*clocktest.Fake)
		r.clock = censusPacingClock{workerClock}
		r.splitReadinessWake(ctx, leases, nil)
	})
	hour := windowTestStart.Add(time.Hour)
	continuations := 0
	for {
		testwait.Until(t, "the end of the pass that spent its budget", func() (int, bool) {
			n := passes()
			return n, n >= continuations+1
		})
		if n := reads(); n != continuations+1 {
			repair := slices.DeleteFunc(loggedRecords(&logs), func(record map[string]any) bool {
				msg, _ := record["msg"].(string)
				return !strings.Contains(msg, "readiness") && record["lease"] != windowReadinessRepairLease
			})
			t.Fatalf("control: %d passes made %d by-number reads; want one read each, as each read spends its pass's budget; the repair logged %v",
				continuations+1, n, repair)
		}
		var owed int
		if err := r.pool.QueryRow(ctx, `select count(*) from pull_request_window_facts
			where repo = 'acme/widgets' and number between 7 and $1 and github_readiness->>'head' is distinct from 'head-' || number`,
			last).Scan(&owed); err != nil {
			t.Fatal(err)
		}
		if owed == 0 {
			t.Fatalf("control: no pull request stays owed after %d passes; want owed work, so the next pass is a continuation", continuations+1)
		}
		next := clock.AwaitArmed(t, "the pass after a pass that spent its budget", 1)[0]
		if delay := next.Sub(clock.Now()); delay != windowWakeGap {
			t.Fatalf("a pass that spent its budget armed its next pass %s after it ended; want the %s wake gap", delay, windowWakeGap)
		}
		if !next.Before(hour) {
			break
		}
		continuations++
		clock.Set(next)
		testwait.Until(t, "the continuation's read of #7", func() (int, bool) {
			n := reads()
			return n, n == continuations+1
		})
	}
	mu.Lock()
	defer mu.Unlock()
	for i := 1; i < len(starts); i++ {
		if gap := starts[i].Sub(starts[i-1]); gap < windowPassTimeout+windowWakeGap {
			t.Errorf("reads of passes that spent their budget began %s apart; want at least %s", gap, windowPassTimeout+windowWakeGap)
		}
	}
	if bound := int(time.Hour / (windowPassTimeout + windowWakeGap)); bound != 14 || continuations > bound {
		t.Errorf("%d continuations in an hour of passes that spent their budget; want at most %d", continuations, bound)
	}
}

func checkReadinessBatchContinuation(t *testing.T, pressure string) {
	t.Helper()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t, "acme/busy", "acme/widgets")
	seedWindowRepository(t, ctx, r.pool)
	if _, err := r.pool.Exec(ctx, `update pull_request_heads set state = 'merged' where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
	seed := func(repo string, first, count int) {
		t.Helper()
		if _, err := r.pool.Exec(ctx, `
			insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ($1, 'main', 'base', '{}', now()) on conflict do nothing`, repo); err != nil {
			t.Fatal(err)
		}
		for _, insert := range []string{`
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, checked_at)
			select $1, n, 'head-' || n, 'branch-' || n, 'main', 'open', now()
			from generate_series($2::int, $3::int) n`, `
			insert into pull_request_window_facts (repo, number, head_sha, github_readiness_invalidated_at)
			select $1, n, 'head-' || n, now() from generate_series($2::int, $3::int) n`} {
			if _, err := r.pool.Exec(ctx, insert, repo, first, first+count-1); err != nil {
				t.Fatal(err)
			}
		}
		fake.readinessRepos[repo] = true
		for number := first; number < first+count; number++ {
			pull := windowTestPull(number, "main")
			pull["baseRef"] = map[string]any{"target": map[string]any{"oid": "base"}}
			pull["reviewDecision"], pull["mergeable"] = "REVIEW_REQUIRED", "MERGEABLE"
			pull["potentialMergeCommit"] = map[string]any{"oid": fmt.Sprintf("merge-%d", number),
				"parents": map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": fmt.Sprintf("head-%d", number)}}}}
			fake.direct[number] = pull
		}
	}
	healthyPulls := windowRepairReads + 1
	if pressure == "busy_sibling_after_timeout" {
		healthyPulls = 2*windowRepairReads + 1
	}
	seed("acme/widgets", 1000, healthyPulls)
	var siblingRequests, healthyRequests atomic.Int32
	var workerClock *clocktest.Fake
	if pressure != "idle" {
		busyPulls := 1
		if pressure == "full_sibling_batch" {
			busyPulls = windowRepairReads + 1
		}
		seed("acme/busy", 5000, busyPulls)
		r.WithGitHubReadiness([]string{"acme/busy", "acme/widgets"}, nil)
		var refuse atomic.Bool
		fake.beforeDirectOf = func(repo string) {
			switch repo {
			case "acme/busy":
				attempt := siblingRequests.Add(1)
				refuse.Store(pressure == "refused_sibling")
				switch {
				case pressure == "repeated_timeout", pressure == "busy_sibling_after_timeout" && attempt == 1:
					workerClock.Advance(windowPassTimeout + 10*time.Second)
				case pressure == "timed_out_sibling" && attempt == 1:
					workerClock.Advance(windowPassTimeout)
				case pressure == "last_second" && attempt == 1:
					workerClock.Advance(windowPassTimeout - time.Second)
				}
			case "acme/widgets":
				if healthyRequests.Add(1) == 1 && pressure == "last_second" {
					workerClock.Advance(time.Second)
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
		fake.mu.Lock()
		workerClock = r.clock.(*clocktest.Fake)
		r.clock = censusPacingClock{workerClock}
		fake.mu.Unlock()
		r.splitReadinessWake(ctx, leases, nil)
	})
	awaitLeaseLine(t, &logs, "dispatch duty: leased pass ran", windowReadinessRepairLease)
	if pressure != "idle" && siblingRequests.Load() == 0 || pressure == "last_second" && healthyRequests.Load() != 1 {
		t.Fatal("control: the configured sibling pressure did not reach a targeted request")
	}
	stored := func() int {
		t.Helper()
		var count int
		if err := r.pool.QueryRow(ctx, `select count(*) from pull_request_window_facts
			where repo = 'acme/widgets' and number >= 1000 and github_readiness->>'base' = 'base'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	for pass := 2; pass <= 4 && stored() < healthyPulls; pass++ {
		at := clock.AwaitArmed(t, "the next readiness pass", 1)[0]
		if delay := at.Sub(clock.Now()); delay != windowWakeGap {
			t.Fatalf("readiness armed a %s delay with a healthy batch still owed, want %s", delay, windowWakeGap)
		}
		if pressure == "busy_sibling_after_timeout" && pass == 3 {
			clock.Set(at.Add(windowReadinessRetry))
		} else {
			clock.Set(at)
		}
		testwait.Until(t, "the readiness pass to release its lease", func() (int, bool) {
			runs := 0
			for _, record := range loggedRecords(&logs) {
				if record["msg"] == "dispatch duty: leased pass ran" && record["lease"] == windowReadinessRepairLease {
					runs++
				}
			}
			return runs, runs >= pass
		})
		if pressure == "busy_sibling_after_timeout" && pass == 2 {
			if count := stored(); count == 0 || count >= healthyPulls || siblingRequests.Load() != 1 {
				t.Fatalf("control: the healthy sibling should have a batch left, stored %d of %d with %d timed-out repository requests",
					count, healthyPulls, siblingRequests.Load())
			}
		}
		if pressure == "busy_sibling_after_timeout" && pass == 3 {
			if got := siblingRequests.Load(); got != 2 {
				t.Fatalf("the exhausted repository had %d requests after five minutes with its sibling still busy, want an initial attempt and a retry", got)
			}
			return
		}
	}
	if count := stored(); count != healthyPulls {
		t.Fatalf("without a wake, stored readiness for %d of %d healthy pulls", count, healthyPulls)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.listReads != 0 {
		t.Fatalf("repair continuation made %d listings, want zero", fake.listReads)
	}
	if pressure == "repeated_timeout" && siblingRequests.Load() != 1 {
		t.Fatalf("the exhausted sibling made %d requests before the healthy repository finished, want one", siblingRequests.Load())
	}
	for number := 1000; number < 1000+healthyPulls; number++ {
		if reads := fake.initialReads[number]; reads != 1 {
			t.Fatalf("pull %d had %d by-number reads, want one", number, reads)
		}
	}
}

func TestReadinessRepairReacquiresFencedRepositoryWithoutBackoff(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	seedWindowRepository(t, ctx, r.pool)
	secondBatchPull := windowReadinessCheckBatch + 1
	seedDueReadinessPulls(t, r, fake, 1, secondBatchPull)

	secondSent, reply := make(chan struct{}), make(chan struct{})
	respond := sync.OnceFunc(func() { close(reply) })
	defer respond()
	var batches atomic.Int32
	fake.mu.Lock()
	fake.beforeDirectContext = func(ctx context.Context) {
		if batches.Add(1) == 2 {
			close(secondSent)
			select {
			case <-reply:
			case <-ctx.Done():
			}
		}
	}
	fake.mu.Unlock()
	var logs lockedBuffer
	r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	clock := startReadinessLoop(t, r, windowReadinessRepairLease, func(ctx context.Context, leases duty.Leases) {
		r.splitReadinessWake(ctx, leases, nil)
	})
	testwait.Receive(t, "the server to receive the second by-number batch", secondSent)
	if !scaleReadinessStored(t, r, 1) {
		t.Fatal("control: the first batch was not stored before the second batch was sent")
	}
	if _, err := duty.AdvanceGeneration(ctx, r.pool, windowReadinessRepairLease); err != nil {
		t.Fatal(err)
	}
	respond()
	awaitLeaseLine(t, &logs, "dispatch duty: leased pass ended by a later holder of its lease; its period is left unserved", windowReadinessRepairLease)
	if scaleReadinessStored(t, r, secondBatchPull) {
		t.Fatalf("control: the fenced worker stored pull #%d", secondBatchPull)
	}
	if got := readinessByNumberReads(fake, secondBatchPull); got != 1 {
		t.Fatalf("control: GitHub received %d by-number reads for pull #%d, want one", got, secondBatchPull)
	}

	retry := windowTestStart.Add(windowWakeGap)
	clock.AwaitArmedAt(t, "the first lease reacquisition", retry)
	clock.Set(retry)
	awaitLeaseLine(t, &logs, "dispatch duty: leased pass ran", windowReadinessRepairLease)
	if stored, reads := scaleReadinessStored(t, r, secondBatchPull), readinessByNumberReads(fake, secondBatchPull); !stored || reads != 2 {
		t.Fatalf("after reacquiring the lease at the next wake gap, pull #%d stored=%t, by-number reads=%d, want stored=true and two reads", secondBatchPull, stored, reads)
	}
}

type readinessPacingDeadlineClock struct {
	*clocktest.Fake
	deadline time.Time
	expired  atomic.Bool
}

func (c *readinessPacingDeadlineClock) Sleep(ctx context.Context, d time.Duration) error {
	if c.Now().Equal(c.deadline.Add(-time.Second)) && d >= time.Second {
		c.Set(c.deadline)
		c.expired.Store(errors.Is(ctx.Err(), context.DeadlineExceeded))
	}
	return ctx.Err()
}

func TestReadinessRepairStoresSecondBatchWhenResponsePacingExpires(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	clock := &readinessPacingDeadlineClock{Fake: clocktest.New(windowTestStart), deadline: windowTestStart.Add(windowPassTimeout)}
	r, fake := newReadinessTestReconcileWithClock(t, clock)
	seedWindowRepository(t, ctx, r.pool)
	secondBatchPull := windowReadinessCheckBatch + 1
	seedDueReadinessPulls(t, r, fake, 1, secondBatchPull)
	var batches atomic.Int32
	fake.mu.Lock()
	fake.beforeDirect = func() {
		if batches.Add(1) == 2 {
			clock.Set(clock.deadline.Add(-time.Second))
		}
	}
	fake.mu.Unlock()

	if _, err := r.refreshGitHubReadiness(ctx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("repair interrupted during response pacing: %v", err)
	}
	if !clock.expired.Load() || readinessByNumberReads(fake, secondBatchPull) != 1 {
		t.Fatalf("control: pull #%d must reach GitHub and its response pacing must expire the pass", secondBatchPull)
	}
	if !scaleReadinessStored(t, r, 1) {
		t.Fatal("control: the first batch was not stored before the pass expired")
	}
	if !scaleReadinessStored(t, r, secondBatchPull) {
		t.Errorf("the second batch's answered pull #%d was not stored before the expired pass returned", secondBatchPull)
	}

	nextPull := secondBatchPull + 1
	seedDueReadinessPulls(t, r, fake, nextPull, nextPull)
	if _, err := r.refreshGitHubReadiness(ctx); err != nil {
		t.Fatalf("fresh readiness pass: %v", err)
	}
	if !scaleReadinessStored(t, r, nextPull) {
		t.Fatalf("control: the fresh pass did not store newly due pull #%d", nextPull)
	}
	if got := readinessByNumberReads(fake, secondBatchPull); got != 1 {
		t.Errorf("the fresh pass read the second batch's answered pull #%d again, got %d by-number reads in total, want one", secondBatchPull, got)
	}
}

func TestReadinessRepairKeepsRulesReadBeforeAnExpiredLandingBatch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	clock := &readinessPacingDeadlineClock{Fake: clocktest.New(windowTestStart), deadline: windowTestStart.Add(windowPassTimeout)}
	r, fake := newReadinessTestReconcileWithClock(t, clock)
	seedWindowRepository(t, ctx, r.pool)
	seedDueReadinessPulls(t, r, fake, 7, 7)
	seedLandingReadinessPull(t, r)
	var batches, ruleReads atomic.Int32
	fake.mu.Lock()
	fake.direct[7] = readinessTestPull("MERGEABLE", "base")
	fake.beforeDirect = func() {
		if batches.Add(1) == 1 {
			clock.Set(clock.deadline.Add(-time.Second))
		}
	}
	fake.readinessRuleTime = func(string) { ruleReads.Add(1) }
	fake.mu.Unlock()

	if _, err := r.refreshGitHubReadiness(ctx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the landing batch's response pacing was interrupted: %v", err)
	}
	if !clock.expired.Load() || readinessByNumberReads(fake, 7) != 1 || ruleReads.Load() != 1 {
		t.Fatalf("control: want the trunk's rules read first and then one landing batch to expire in response pacing, expired=%t batches=%d rules=%d",
			clock.expired.Load(), readinessByNumberReads(fake, 7), ruleReads.Load())
	}
	var base, review *string
	var rules bool
	if err := r.pool.QueryRow(ctx, `select github_readiness->>'base', github_readiness->>'review',
		nullif(github_readiness->'rules', 'null'::jsonb) is not null
		from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&base, &review, &rules); err != nil {
		t.Fatal(err)
	}
	if base == nil || *base != "base" || review == nil || *review != "APPROVED" || !rules {
		t.Errorf("the expired pass must retain the answered base, approval and the rules read before the batch: base=%v review=%v rules=%t", base, review, rules)
	}
	if _, err := r.refreshGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	if ruleReads.Load() != 1 || readinessByNumberReads(fake, 7) != 1 {
		t.Errorf("a fresh pass read the stored landing pull again: by-number=%d rules=%d", readinessByNumberReads(fake, 7), ruleReads.Load())
	}
}

func TestReadinessRepairRetriesConfirmationAfterExpiryBeforeSend(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	clock := censusPacingClock{clocktest.New(windowTestStart)}
	r, fake := newReadinessTestReconcileWithClock(t, clock)
	seedWindowRepository(t, ctx, r.pool)
	seedDueReadinessPulls(t, r, fake, 7, 7)
	fake.mu.Lock()
	fake.direct[7]["state"] = "CLOSED"
	fake.rest[7] = windowRESTPullAt(7, "a change", "main", "head-7")
	fake.rest[7]["state"] = "closed"
	fake.mu.Unlock()
	if _, err := r.github.RepositoryToken(ctx, "acme", "widgets"); err != nil {
		t.Fatalf("prime the repository token before installing the request permit: %v", err)
	}
	var logs lockedBuffer
	r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	before := fake.requests.Load()
	var confirmations atomic.Int32
	var expired atomic.Bool
	guarded := githubapp.WithRESTRequestPermit(ctx, func(asked context.Context, _ githubapp.RequestAttempt, _ func() error) (func(bool), *githubrate.Ticket, error) {
		if readinessByNumberReads(fake, 7) == 0 {
			return func(bool) {}, nil, nil
		}
		confirmations.Add(1)
		clock.Set(windowTestStart.Add(windowPassTimeout))
		err := asked.Err()
		expired.Store(errors.Is(err, context.DeadlineExceeded))
		if err != nil {
			return nil, nil, err
		}
		return func(bool) {}, nil, nil
	})
	if _, err := r.refreshGitHubReadiness(guarded); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("readiness pass interrupted before REST confirmation: %v", err)
	}
	if reads, permits := readinessByNumberReads(fake, 7), confirmations.Load(); !expired.Load() || reads != 1 || permits != 1 {
		t.Fatalf("control: got %d by-number reads, %d confirming permits and deadline expiry=%t, want one read, one permit and an expired pass", reads, permits, expired.Load())
	}
	var attempts []any
	for _, line := range loggedRecords(&logs) {
		if line["msg"] == "dispatch: merge window readiness repair requests" {
			counts, _ := line["requests"].([]any)
			attempts = append(attempts, counts...)
		}
	}
	if len(attempts) != 2 {
		t.Fatalf("want the trunk's rules read and one GraphQL transport attempt for the expired pass, got %v", attempts)
	}
	for i, endpoint := range []string{"GET /repos/{owner}/{repo}/rules/branches/{branch}", "POST /graphql"} {
		if attempt, _ := attempts[i].(map[string]any); attempt["endpoint"] != endpoint || attempt["count"] != float64(1) {
			t.Fatalf("want the rules read and one GraphQL attempt and no REST pull attempts, got %v", attempts)
		}
	}
	if got := fake.requests.Load() - before; got != 2 {
		t.Fatalf("the warmed client sent %d requests during the expired pass, want the trunk's rules and the by-number query", got)
	}
	if got := windowRESTReads(fake)["acme/widgets#7"]; got != 0 {
		t.Fatalf("the expired pass sent %d confirming REST requests, want zero", got)
	}

	next, err := r.nextPendingGitHubReadiness(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := clock.Now().Add(windowWakeGap); !next.Equal(want) {
		t.Errorf("the unsent confirmation left pull #7 due at %s, want it due at the next wake gap %s", next, want)
	}
	if _, err := r.refreshGitHubReadiness(ctx); err != nil {
		t.Fatalf("fresh readiness pass: %v", err)
	}
	if reads, state := windowRESTReads(fake)["acme/widgets#7"], readHead(t, ctx, r.pool, "acme/widgets", 7).State; reads != 1 || state != "closed" {
		t.Errorf("a fresh pass sent %d confirming REST requests and left pull #7 %q, want one request and closed", reads, state)
	}
}

func seedDueReadinessPulls(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, first, last int) {
	t.Helper()
	if _, err := r.pool.Exec(t.Context(), `with heads as (
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state)
		select 'acme/widgets', n, 'head-' || n, 'branch-' || n, 'main', 'open'
		from generate_series($1::integer, $2::integer) n
		on conflict (repo, number) do nothing
	)
	insert into pull_request_window_facts (repo, number, head_sha, github_readiness_invalidated_at)
	select 'acme/widgets', n, 'head-' || n, statement_timestamp()
	from generate_series($1::integer, $2::integer) n
	on conflict (repo, number) do update set github_readiness_invalidated_at = excluded.github_readiness_invalidated_at`, first, last); err != nil {
		t.Fatalf("invalidate readiness for pulls #%d through #%d: %v", first, last, err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	for number := first; number <= last; number++ {
		pull := windowTestPull(number, "main")
		pull["baseRef"] = map[string]any{"target": map[string]any{"oid": "base"}}
		pull["reviewDecision"], pull["mergeable"] = "REVIEW_REQUIRED", "CONFLICTING"
		fake.direct[number] = pull
	}
}

func readinessByNumberReads(fake *windowTestGitHub, number int) int {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.initialReads[number]
}

func scaleReadinessStored(t *testing.T, r *WindowReconcile, number int) bool {
	t.Helper()
	var stored bool
	if err := r.pool.QueryRow(t.Context(), `select exists (
		select from pull_request_window_facts
		where repo = 'acme/widgets' and number = $1 and github_readiness->>'head' = $2
			and github_readiness->>'base' = 'base' and github_readiness->>'review' = 'REVIEW_REQUIRED'
	)`, number, fmt.Sprintf("head-%d", number)).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	return stored
}

func seedPassingMergedReview(t *testing.T) (*WindowReconcile, *windowTestGitHub) {
	t.Helper()
	r, fake, p := seedWaitingMergedReview(t)
	fake.mu.Lock()
	p["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 9511)
	fake.mu.Unlock()
	return r, fake
}

func requireMergedReviewRead(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, want int) {
	t.Helper()
	var state *string
	if err := r.pool.QueryRow(t.Context(), `select github_readiness#>>'{head_checks,contexts,0,state}'
		from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	read := state != nil && *state == "COMPLETED"
	if got := readinessByNumberReads(fake, 7); got != want || read != (want > 0) {
		t.Fatalf("the merged-review pass read #7 %d times and recorded its checks %t, want %d reads", got, read, want)
	}
}

// TestAMergedReviewPassASiblingHoldsRunsOnceTheLeaseIsFree: a sibling holds the merged-review
// checks' lease at the first pass, as its own merged-review pass or its read at start does. The
// pass that the lease refused reads nothing and tries again before the next period, and once the
// sibling has given the lease back it reads and serves its period.
//
// Fails where a refused pass waits for the next period, which leaves the checks unread for up to
// five minutes after the sibling gave the lease back.
func TestAMergedReviewPassASiblingHoldsRunsOnceTheLeaseIsFree(t *testing.T) {
	t.Parallel()
	r, fake := seedPassingMergedReview(t)
	var buffer lockedBuffer
	r.logger = slog.New(slog.NewJSONHandler(&buffer, nil))
	release := holdWindowLeaseElsewhere(t, r, windowReadinessChecksLease)
	clock := startReadinessLoop(t, r, windowReadinessChecksLease, func(ctx context.Context, leases duty.Leases) {
		go r.runMergedReviewChecks(ctx, leases, windowTestStart)
	})
	awaitLeaseLine(t, &buffer, "dispatch duty: leased pass skipped", windowReadinessChecksLease)
	requireMergedReviewRead(t, r, fake, 0)
	release()
	retry := clock.AwaitArmed(t, "the retry after the skipped lease", 1)[0]
	if !retry.Before(windowTestStart.Add(windowReadinessSweepInterval)) {
		t.Fatalf("after a held lease the merged-review pass waits until %v, the next period", retry)
	}
	clock.Set(retry)
	awaitLeaseLine(t, &buffer, "dispatch duty: leased pass ran", windowReadinessChecksLease)
	next := clock.AwaitArmed(t, "the pass after the served period", 1)[0]
	requireMergedReviewRead(t, r, fake, 1)
	if want := retry.Add(windowReadinessSweepInterval); !next.Equal(want) {
		t.Fatalf("after the retry served its period the merged-review pass runs again at %v, want %v", next, want)
	}
}

// TestAMergedReviewPassRunsBesideACensusPass: a census pass holds the backstop's lease, here in a
// sibling, past the merged-review pass's time. The merged-review pass runs at its time under its
// own lease and reads the merged pull request's checks, and its next pass is one period later.
//
// Fails where the merged-review pass takes the backstop's lease or waits for the census's turn,
// which holds every repository's merged-review checks until the census pass ends.
func TestAMergedReviewPassRunsBesideACensusPass(t *testing.T) {
	t.Parallel()
	r, fake := seedPassingMergedReview(t)
	var buffer lockedBuffer
	r.logger = slog.New(slog.NewJSONHandler(&buffer, nil))
	holdWindowLeaseElsewhere(t, r, windowReadinessSweepLease)
	clock := startReadinessLoop(t, r, windowReadinessChecksLease, func(ctx context.Context, leases duty.Leases) {
		go r.runMergedReviewChecks(ctx, leases, windowTestStart)
	})
	awaitLeaseLine(t, &buffer, "dispatch duty: leased pass ran", windowReadinessChecksLease)
	next := clock.AwaitArmed(t, "the merged-review pass after its period", 1)[0]
	requireMergedReviewRead(t, r, fake, 1)
	if want := windowTestStart.Add(windowReadinessSweepInterval); !next.Equal(want) {
		t.Fatalf("a merged-review pass at %v beside a census pass runs again at %v, want %v", windowTestStart, next, want)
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

// TestAReadinessReadLeavesAnUnansweredPullRequestsOlderObservationUnread: an earlier read left #7
// with an observation that reads it ready, at the head and the base it still has. A read that lists
// every open pull request leaves #7 out of GitHub's answer and records the repository's completion:
// the first one ("first_read"), or a later one that renews it ("later_read"). #7 is then unread on
// its own, as no read of this completion answered it, and #8, which the read answered, is judged
// ready.
//
// Fails where the completion keeps the observation of a pull request the read did not answer, so the
// window reads #7 ready from the earlier read, or where a read that leaves one pull request out
// renews no completion the repository already has.
func TestAReadinessReadLeavesAnUnansweredPullRequestsOlderObservationUnread(t *testing.T) {
	t.Parallel()
	for _, first := range []bool{true, false} {
		name := "later_read"
		if first {
			name = "first_read"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base"), readyReadinessPull(8)}
			fake.readinessBranchRules = []any{map[string]any{"type": "pull_request", "parameters": map[string]any{"required_approving_review_count": 1}}}
			seedWindowHead(t, ctx, r.pool, "acme/widgets", 8, "main")
			primeReadiness(t, r)
			if unread, _, got := readinessVerdicts(t, r); unread != "" || !got[7].Ready || !got[8].Ready {
				t.Fatalf("control: after a complete read the window is unread %q with verdicts %+v; want #7 and #8 ready", unread, got)
			}
			seeded := seedReadinessCoverage(t, r)
			if first {
				clearReadinessCoverage(t, r)
			}
			fake.mu.Lock()
			fake.omitDirect = map[int]bool{7: true}
			fake.mu.Unlock()
			if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) {
				t.Fatalf("the read without #7 ended with %v, want it incomplete", err)
			}
			if !readinessCoverageRenewed(t, r, seeded) {
				t.Fatalf("the read that listed every open pull request left the completion at %v, want one after %v", readinessCoverage(t, r), seeded)
			}
			unread, _, got := readinessVerdicts(t, r)
			if unread != "" || !got[8].Ready {
				t.Errorf("after the read the window is unread %q and #8 is %+v; want the window read and #8 ready", unread, got[8])
			}
			if seven, ok := got[7]; !ok || seven.Ready || seven.Unread == "" {
				t.Errorf("after the read left #7 out, #7 is %+v (in the window: %t); want it unread on its own, not ready from the earlier read", seven, ok)
			}
		})
	}
}

// TestTheRepairReadsAgainAPullRequestTheSweepMadeUnread: a sweep that GitHub answers without #7 makes
// #7's earlier observation unread and its draft flag unknown, and wakes the repair. The repair reads
// #7 again and records its readiness and its draft flag together, so #7 is judged as the ready pull
// request it is, and at no time as a ready draft.
//
// Fails where the sweep wakes no repair, or where the repair's read leaves the draft flag unknown.
func TestTheRepairReadsAgainAPullRequestTheSweepMadeUnread(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const repo = "acme/widgets"
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{map[string]any{"type": "pull_request", "parameters": map[string]any{"required_approving_review_count": 1}}}
	primeReadiness(t, r)
	draft := func() *bool {
		t.Helper()
		var got *bool
		if err := r.pool.QueryRow(ctx, `select draft from pull_request_window_facts where repo = $1 and number = 7`, repo).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if _, _, got := readinessVerdicts(t, r); !got[7].Ready || draft() == nil || *draft() {
		t.Fatalf("control: after a complete read #7 is %+v with the draft flag %v; want it ready and no draft", got[7], draft())
	}
	conn := listenConn(t, ctx, r.pool, MergeWindowRefreshChannel)
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatalf("control: the complete read: %v", err)
	}
	requireNotifiedBeforeMarker(t, ctx, r.pool, conn, MergeWindowRefreshChannel, "control: a read that makes nothing unread", false)
	seedReadinessCoverage(t, r)
	fake.mu.Lock()
	fake.omitDirect = map[int]bool{7: true}
	fake.mu.Unlock()
	if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) {
		t.Fatalf("the read without #7 ended with %v, want it incomplete", err)
	}
	if _, _, got := readinessVerdicts(t, r); got[7].Ready || got[7].Unread == "" || draft() != nil {
		t.Fatalf("after the read left #7 out, #7 is %+v with the draft flag %v; want it unread and the flag unknown", got[7], draft())
	}
	if notifiedBeforeMarker(t, ctx, r.pool, conn, MergeWindowRefreshChannel) == nil {
		t.Fatal("the sweep that made #7 unread woke no repair")
	}
	fake.mu.Lock()
	delete(fake.omitDirect, 7)
	fake.mu.Unlock()
	if _, err := r.refreshGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	if _, pulls, got := readinessVerdicts(t, r); !got[7].Ready || pulls[7].Draft || draft() == nil || *draft() {
		t.Fatalf("after the repair #7 is %+v, a draft=%t, with the stored flag %v; want it ready and no draft", got[7], pulls[7].Draft, draft())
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
			r.readGitHubReadinessAtStart(ctx, leases, leases)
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

func TestAReadinessReadAtStartWhoseLeaseIsHeldElsewhereIsTriedAgainUntilItsContextEnds(t *testing.T) {
	t.Parallel()
	r, _ := newReadinessTestReconcile(t)
	holdWindowLeaseElsewhere(t, r, windowReadinessSweepLease)
	ended := make(chan struct{})
	var stop context.CancelFunc
	clock := startReadinessLoop(t, r, windowReadinessSweepLease, func(ctx context.Context, leases duty.Leases) {
		ctx, stop = context.WithCancel(ctx)
		go func() {
			defer close(ended)
			r.readGitHubReadinessAtStart(ctx, leases, leases)
		}()
	})
	for _, wait := range []time.Duration{time.Second, 2 * time.Second} {
		next := clock.Now().Add(wait)
		clock.AwaitArmedAt(t, "the wait before the next read at start", next)
		clock.Set(next)
	}
	clock.AwaitArmedAt(t, "the wait that the end of the context cuts short", clock.Now().Add(4*time.Second))
	stop()
	testwait.Receive(t, "the end of the read at start", ended)
}

// TestAReadinessReadAtStartWaitsForASiblingHoldingTheMergedReviewLease: a sibling holds the
// merged-review checks' lease at start, as its merged-review pass does while it reads. The read at
// start, which reads those checks too, reads nothing and tries again one second later; once the
// sibling has given the lease back it reads and records coverage.
//
// Fails where the read at start takes only the backstop's lease, which lets its merged-review
// reads run beside a sibling's and read the same pull request twice.
func TestAReadinessReadAtStartWaitsForASiblingHoldingTheMergedReviewLease(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	var buffer lockedBuffer
	r.logger = slog.New(slog.NewJSONHandler(&buffer, nil))
	release := holdWindowLeaseElsewhere(t, r, windowReadinessChecksLease)
	ended := make(chan struct{})
	clock := startReadinessLoop(t, r, windowReadinessSweepLease, func(ctx context.Context, leases duty.Leases) {
		go func() {
			defer close(ended)
			r.readGitHubReadinessAtStart(ctx, leases, leases)
		}()
	})
	awaitLeaseLine(t, &buffer, "dispatch duty: leased pass skipped", windowReadinessChecksLease)
	retry := windowTestStart.Add(time.Second)
	clock.AwaitArmedAt(t, "the next read at start after the held lease", retry)
	if reads := slices.DeleteFunc(loggedRecords(&buffer), func(record map[string]any) bool {
		return record["msg"] != "dispatch: merge window readiness census"
	}); len(reads) != 0 || readinessCoverage(t, r) != nil {
		t.Fatalf("the read at start read %v while a sibling held the merged-review lease; want no read", reads)
	}
	release()
	clock.Set(retry)
	testwait.Receive(t, "the end of the read at start", ended)
	if readinessCoverage(t, r) == nil {
		t.Fatal("the read at start that took the free leases recorded no coverage")
	}
}

// TestTheReadinessScheduleAfterAReadAtStartLeftToASiblingWaitsOneInterval: at start a sibling
// holds the sweep's lease, and each readiness repository already holds coverage, so the read at
// start ends without a read of its own. The sibling then gives the lease back. The schedule's first
// sweep is one interval after the start, as where the read at start read each repository.
//
// Fails where the schedule takes a repository this process has not read as due at once, which reads
// each repository again just after the sibling read it.
func TestTheReadinessScheduleAfterAReadAtStartLeftToASiblingWaitsOneInterval(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(t.Context(), `update merge_window_repositories set github_readiness_complete_at = clock_timestamp()
		where repo = 'acme/widgets'`); err != nil {
		t.Fatal(err)
	}
	var buffer lockedBuffer
	r.logger = slog.New(slog.NewJSONHandler(&buffer, nil))
	release := holdWindowLeaseElsewhere(t, r, windowReadinessSweepLease)
	ended, released := make(chan struct{}, 1), make(chan struct{})
	clock := startReadinessLoop(t, r, windowReadinessSweepLease, func(ctx context.Context, leases duty.Leases) {
		go func() {
			r.readGitHubReadinessAtStart(ctx, leases, leases)
			ended <- struct{}{}
			select {
			case <-released:
			case <-ctx.Done():
				return
			}
			r.runGitHubReadinessSweep(ctx, leases, nil)
		}()
	})
	testwait.Receive(t, "the end of the read at start", ended)
	release()
	close(released)
	clock.AwaitArmedAt(t, "the first sweep one interval after the start", windowTestStart.Add(windowReadinessSweepInterval))
	if reads := slices.DeleteFunc(loggedRecords(&buffer), func(record map[string]any) bool {
		return record["msg"] != "dispatch: merge window readiness census"
	}); len(reads) != 0 {
		t.Fatalf("the schedule read %v before its first sweep; want no read until one interval after the start", reads)
	}
}

// TestTheReadinessScheduleStartsAtTheDueTimeOfTheReadAtStart: the read at start of acme/widgets
// begins at the start of the test's clock, and the schedule takes over two minutes later, as where
// that read took two minutes. The schedule's first sweep is five minutes after the read at start
// began, not five minutes after the schedule took over.
//
// Fails where the schedule holds its next sweep a whole interval from the moment it takes over,
// which puts its first sweep as late as the read at start took.
func TestTheReadinessScheduleStartsAtTheDueTimeOfTheReadAtStart(t *testing.T) {
	t.Parallel()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	r.readinessUnrepaired.Store(true)
	if err := r.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	ended, handoff := make(chan struct{}, 1), make(chan struct{})
	clock := startReadinessLoop(t, r, windowReadinessSweepLease, func(ctx context.Context, leases duty.Leases) {
		go func() {
			r.readGitHubReadinessAtStart(ctx, leases, leases)
			ended <- struct{}{}
			select {
			case <-handoff:
			case <-ctx.Done():
				return
			}
			r.runGitHubReadinessSweep(ctx, leases, nil)
		}()
	})
	testwait.Receive(t, "the end of the read at start", ended)
	if readinessCoverage(t, r) == nil {
		t.Fatal("control: the read at start recorded no coverage")
	}
	clock.Set(windowTestStart.Add(2 * time.Minute))
	backdateReadinessCensus(t, r, "acme/widgets", 2*time.Minute)
	close(handoff)
	clock.AwaitArmedAt(t, "the first sweep five minutes after the read at start began", windowTestStart.Add(windowReadinessSweepInterval))
}
