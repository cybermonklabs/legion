package delivery

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func listRuns(ctx context.Context, q store.Queryer, repo string, kind DeliveryRunKind, branch string, since time.Time) ([]DeliveryRun, error) {
	rows, err := q.Query(ctx, `
		select `+RunColumns+`
		from delivery_runs r
		where r.repo = $1 and r.kind = $2 and `+runCreatedAt+` >= $3 and ($4 = '' or r.head_branch = $4)
		order by `+runCreatedAt+`, r.run_id
		limit $5
	`, repo, string(kind), since, branch, maxRunsPerWindow)
	if err != nil {
		return nil, err
	}
	return collectRuns(rows)
}

func attributeLinearHistory(t *testing.T, ctx context.Context, pool *store.Pool, repo string, production Production) {
	t.Helper()
	for _, table := range []string{"pull_request_deploys", "deploys"} {
		if _, err := pool.Exec(ctx, "delete from "+table); err != nil {
			t.Fatalf("clear %s: %v", table, err)
		}
	}
	epoch := time.Unix(0, 0)
	runs, err := listRuns(ctx, pool, repo, DeliveryRunKindDeploy, "main", epoch)
	if err != nil {
		t.Fatalf("read the deploy runs: %v", err)
	}
	jobs, err := ListRunJobsForRuns(ctx, pool, repo, runIDsOf(runs), production.JudgedJobNames())
	if err != nil {
		t.Fatalf("read the deploy runs' jobs: %v", err)
	}
	applies := ProductionApplies(runs, jobs, production).Applies
	heads := map[int64]string{}
	for _, run := range runs {
		heads[run.RunID] = run.HeadSHA
	}
	deployOf := map[int64]int64{}
	for _, apply := range applies {
		var id int64
		if err := pool.QueryRow(ctx, `insert into deploys (repo, program, commit_sha, deployed_at, source, run_id, url, recorded_by, run_completed_at, fanned_out_at)
			values (lower($1), 'delivery', $2, $3, 'delivery_run', $4, '', '{"kind":"system","id":"test"}', $3, $3) returning id`,
			repo, heads[apply.RunID], apply.CompletedAt, apply.RunID).Scan(&id); err != nil {
			t.Fatalf("record the deploy of run %d: %v", apply.RunID, err)
		}
		deployOf[apply.RunID] = id
	}
	rows, err := pool.Query(ctx, `select number, merged_at, coalesce(merge_commit_sha, '') from delivery_pull_requests
		where lower(repo) = lower($1) and merged_at is not null`, repo)
	if err != nil {
		t.Fatalf("read the pull requests: %v", err)
	}
	defer rows.Close()
	var numbers []int32
	var merges []string
	var deploys []int64
	for rows.Next() {
		var number int32
		var merged time.Time
		var merge string
		if err := rows.Scan(&number, &merged, &merge); err != nil {
			t.Fatal(err)
		}
		holder := slices.IndexFunc(applies, func(apply Apply) bool { return apply.CreatedAt.After(merged) })
		if holder < 0 {
			continue
		}
		if merge == "" {
			merge = fmt.Sprintf("%040x", number)
		}
		numbers, merges, deploys = append(numbers, number), append(merges, merge), append(deploys, deployOf[applies[holder].RunID])
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into pull_request_deploys (repo, number, merge_sha, deploy_id)
		select lower($1), number, merge, deploy from unnest($2::int[], $3::text[], $4::bigint[]) as attributed(number, merge, deploy)`,
		repo, numbers, merges, deploys); err != nil {
		t.Fatalf("attribute the pull requests of %s: %v", repo, err)
	}
}
