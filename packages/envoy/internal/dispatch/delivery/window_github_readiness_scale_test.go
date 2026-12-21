package delivery

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

// Advance the fake through production pacing sleeps, not just GitHub time. A deadline still
// cancels its context when the fake reaches it. Neither phase uses a real network sleep.
type censusPacingClock struct{ *clocktest.Fake }

func (c censusPacingClock) Sleep(ctx context.Context, d time.Duration) error {
	if d > 0 {
		c.Advance(d)
	}
	return ctx.Err()
}

func TestGitHubReadinessCensusesFitSeparateBudgets(t *testing.T) {
	const pulls, candidates = 1100, 578
	const repo = "acme/widgets"
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	r.WithEveryPullRequest([]string{repo})
	clock := censusPacingClock{clocktest.New(windowTestStart)}
	r.clock = clock
	fake.pulls = make([]map[string]any, 0, pulls)
	fake.readinessPages = map[string]map[string]any{}
	longRollups := 0
	for n := 1; n <= pulls; n++ {
		p := windowTestPull(n, "main")
		head := fmt.Sprintf("head-%d", n)
		p["baseRef"] = map[string]any{"target": map[string]any{"oid": "base"}}
		p["reviewDecision"], p["mergeable"] = "APPROVED", "MERGEABLE"
		p["potentialMergeCommit"] = map[string]any{"oid": fmt.Sprintf("merge-%d", n), "readinessMerge": nil,
			"parents": map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": head}}}}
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
				p["readinessHead"] = page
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
		select $1, n, 'head-' || n, 'branch-' || n, 'main', 'open' from generate_series(1, $2::integer) n
		on conflict do nothing`, repo, pulls); err != nil {
		t.Fatal(err)
	}
	fake.readinessQueryTime = func(_, query string) {
		switch {
		case strings.Contains(query, "pullRequests(states:OPEN") && strings.Contains(query, "latestOpinionatedReviews") && !strings.Contains(query, "statusCheckRollup"):
			// 63 seconds of observed GitHub time over 11 baseline list pages.
			clock.Advance(5700 * time.Millisecond)
		case strings.Contains(query, "object(oid:"):
			clock.Advance(170 * time.Millisecond)
		case strings.Contains(query, "statusCheckRollup"):
			// Measured expanded shape: 2.2 seconds for 20 subjects. The check-only query
			// costs no more in the stand-in, but the test charges the expanded rate anyway.
			n := strings.Count(query, "pullRequest(number:")
			if n == 0 {
				n = 20
			}
			clock.Advance(time.Duration(n) * 110 * time.Millisecond)
		case strings.Contains(query, "pullRequests(states:OPEN"):
			// Ask the independent subject list for a cheap page, with no review rows or rollups.
			clock.Advance(time.Second)
		default:
			clock.Advance(200 * time.Millisecond)
		}
	}
	start := clock.Now()
	if err := r.Pass(ctx); err != nil || clock.Now().Sub(start) >= windowPassTimeout {
		t.Fatalf("ordinary census took %v (limit %v): %v", clock.Now().Sub(start), windowPassTimeout, err)
	}
	read, err := ReadWindow(ctx, r.pool, repo)
	if err != nil || read.Repository == nil || read.Repository.GitHubReadinessCompleteAt != nil {
		t.Fatalf("ordinary census stamped readiness coverage: %+v, %v", read.Repository, err)
	}
	start = clock.Now()
	if err := r.sweepGitHubReadiness(ctx); err != nil || clock.Now().Sub(start) >= 9*time.Minute {
		t.Fatalf("readiness census took %v (health target below 9 minutes): %v", clock.Now().Sub(start), err)
	}
	var count int
	if err := r.pool.QueryRow(ctx, `select count(*) from pull_request_window_facts
		where repo = $1 and github_readiness is not null`, repo).Scan(&count); err != nil || count != pulls {
		t.Fatalf("sweep covered %d/%d subjects: %v", count, pulls, err)
	}
	read, err = ReadWindow(ctx, r.pool, repo)
	if err != nil || read.Repository == nil || read.Repository.GitHubReadinessCompleteAt == nil {
		t.Fatalf("complete sweep did not stamp readiness coverage: %+v, %v", read.Repository, err)
	}
}

func TestGitHubReadinessLeavesLegacyRepositoryQueriesUnchanged(t *testing.T) {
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
