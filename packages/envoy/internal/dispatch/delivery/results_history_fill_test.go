package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
)

func TestResultsHistoryFillResumesAtRefusedPull(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	if _, err := pool.Exec(ctx, `update issues set status = 'verifying' where key = $1`, issues.own); err != nil {
		t.Fatal(err)
	}
	for _, link := range []string{
		"https://github.com/acme/widgets/pull/10",
		"https://github.com/acme/widgets/pull/2",
		"https://github.com/another/tools/pull/1",
	} {
		if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'pull_request')`, issues.own, link); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Now()
	for _, merge := range []struct {
		number int
		at     time.Time
	}{{6, at}, {7, at.Add(-48 * time.Hour)}} {
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: "acme/gadgets", Number: merge.number, State: "merged",
			HeadSHA: "1111111111111111111111111111111111111111", BaseRef: "main",
			MergeCommitSHA: "2222222222222222222222222222222222222222",
			MergedAt: &merge.at, CheckedAt: &merge.at, EventAt: &merge.at,
		}); err != nil {
			t.Fatal(err)
		}
	}

	var calls []int
	refuse := true
	fill := resultsHistoryFill{
		pool: pool,
		pull: func(_ context.Context, _ string, number int) error {
			calls = append(calls, number)
			if number == 10 && refuse {
				return githubapp.ErrResultsRepairBudgetExhausted
			}
			return nil
		},
	}
	since := at.Add(-24 * time.Hour)
	first, err := fill.run(ctx, since, 100)
	if !errors.Is(err, githubapp.ErrResultsRepairBudgetExhausted) || first.Completed != 1 || first.Repo != "acme/widgets" || first.Number != 2 || first.Exhausted {
		t.Fatalf("first fill = %+v, %v; want one completed pull and cursor at acme/widgets#2", first, err)
	}
	refuse = false
	second, err := fill.run(ctx, at.Add(time.Hour), 100)
	if err != nil || second.Completed != 3 || !second.Exhausted || !reflect.DeepEqual(calls, []int{2, 10, 10, 1, 6}) {
		t.Fatalf("resumed fill = %+v, %v; attempted pulls %v, want [2 10 10 1 6]", second, err, calls)
	}
	third, err := fill.run(ctx, since, 100)
	if err != nil || third.Completed != 0 || !third.Exhausted || len(calls) != 5 {
		t.Fatalf("exhausted fill = %+v, %v; attempted pulls %v, want no more work", third, err, calls)
	}
}

func TestResultsHistoryFillWritesAnUncoveredCohortAndLegacyBranch(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 395)
	const (
		width  = 17
		tip    = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		legacy = "0000000000000000000000000000000000000001"
	)
	var artifact string
	if err := pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ($1, $2, 'verification', 'verification.md', 'doc', '{"kind":"system","id":"test"}')
		returning id::text
	`, issue, deliveryProject).Scan(&artifact); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into document_block_texts (artifact_id, block_id, version, text)
		values ($1::uuid, 'basis', 1, $2), ($1::uuid, 'basis', 2, $3)
	`, artifact, ":::check{#basis when=\"default_branch\"}\nCheck the trunk.\n:::\n",
		":::check{#basis when=\"before_merge\"}\nCheck the head.\n:::\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
			check_version, check_sha256, role, commit_sha, verdict, actor, comparison_phase)
		select $1, $1, $2::uuid, 'basis', 1, repeat('0', 64), 'tester', lpad(to_hex(n), 40, '0'),
			'pass', '{"kind":"user","id":"test"}', case when n > 1 then 'before_merge' end
		from generate_series(1, $3::int) as ord(n)
	`, issue, artifact, width); err != nil {
		t.Fatal(err)
	}
	if err := RecordResultsPush(ctx, pool, deliveryRepo, "main", "", tip, "main", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	fake := newFakeGitHub(t)
	var discovery, compare atomic.Int32
	allDiscovered := make(chan struct{})
	fake.handle("GET /repos/"+deliveryRepo+"/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		if discovery.Add(1) == width {
			close(allDiscovered)
		}
		select {
		case <-allDiscovered:
			fmt.Fprint(w, "[]")
		case <-r.Context().Done():
		}
	})
	fake.handle("GET /repos/"+deliveryRepo+"/compare/"+tip+"..."+legacy, func(w http.ResponseWriter, _ *http.Request) {
		compare.Add(1)
		mustEncode(t, w, map[string]any{"status": "behind"})
	})
	client := fake.newTestClient(githubapp.WithLimits(ratelimit.New(pool)))
	since := time.Now().Add(-24 * time.Hour)
	progress, err := FillResultsHistory(ctx, pool, client, nil, nil, since, 100, 12*time.Second)
	if err != nil || !progress.Exhausted || progress.Completed != width {
		var priorityRefusals int
		outcomeErr := pool.QueryRow(ctx, `
			select count(*) from results_commit_pull_outcomes
			where strpos(failure, $1) > 0
		`, ratelimit.ErrResultsRepairActive.Error()).Scan(&priorityRefusals)
		t.Fatalf("fill = %+v, %v; want %d completed commits; fake saw %d discovery sends, recorded %d repair-priority refusals (query: %v)",
			progress, err, width, discovery.Load(), priorityRefusals, outcomeErr)
	}
	if discovery.Load() != width || compare.Load() != 1 || fake.tokenMints.Load() != 1 {
		t.Fatalf("sent %d discovery, %d branch comparisons and %d token POSTs; want %d, 1 and 1",
			discovery.Load(), compare.Load(), fake.tokenMints.Load(), width)
	}
	shas := make([]string, width)
	for i := range shas {
		shas[i] = fmt.Sprintf("%040x", i+1)
	}
	proved, err := ResultsAnsweredCommitPulls(ctx, pool, shas, time.Now().Add(2*time.Hour))
	if err != nil || len(proved) != width {
		t.Fatalf("coverage after temporary legacy holds expire = %v, %v; want %d durable answers", proved, err, width)
	}
	branches, err := ResultsBranchAnswers(ctx, pool, deliveryRepo, "main", []string{legacy})
	if err != nil || branches[legacy] != BranchCarries {
		t.Fatalf("the result proved on version 1 has the wrong branch answer: %v, %v", branches, err)
	}
	if resumed, err := FillResultsHistory(ctx, pool, client, nil, nil, since, 100, 12*time.Second); err != nil || !resumed.Exhausted || resumed.Completed != 0 || discovery.Load() != width || compare.Load() != 1 {
		t.Fatalf("second fill = %+v, %v; want exhausted with no new sends", resumed, err)
	}
}
