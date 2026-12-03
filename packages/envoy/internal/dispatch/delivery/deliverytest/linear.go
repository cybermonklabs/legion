package deliverytest

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ShipAsALinearHistory records each production apply of the deploy repository's deploy runs on main
// as the deploy the delivery timeline records of it (delivery.RecordProductionDeploys' row), and
// attributes each merged pull request of the deploy repository to the first of them, by
// completion, whose run GitHub created after the merge: on a history whose main is linear, that is
// the first deploy whose commit holds the merge, which the reconcile's attribution step would find
// (pull_request_deploys). A test that seeds runs and pull requests with no commits to compare calls
// it once its history and its delivery settings are written, in place of that step. It replaces
// every deploy and attribution stored before, and logs each attributed pull request's change as the
// step does.
func ShipAsALinearHistory(t testing.TB, pool *store.Pool) {
	t.Helper()
	ctx := t.Context()
	settings, err := delivery.GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("read the delivery settings: %v", err)
	}
	if _, err := pool.Exec(ctx, `delete from pull_request_deploys`); err != nil {
		t.Fatalf("clear pull_request_deploys: %v", err)
	}
	if _, err := pool.Exec(ctx, `delete from deploys`); err != nil {
		t.Fatalf("clear deploys: %v", err)
	}
	epoch := time.Unix(0, 0)
	runs, err := delivery.ReadApplyRows(ctx, pool, settings, epoch)
	if err != nil {
		t.Fatalf("read the deploy runs: %v", err)
	}
	applies := delivery.ProductionApplies(runs.Runs, runs.Jobs, settings.Production()).Applies
	heads := map[int64]string{}
	for _, run := range runs.Runs {
		heads[run.RunID] = run.HeadSHA
	}
	deployOf := map[int64]int64{}
	for _, apply := range applies {
		commit := heads[apply.RunID]
		if len(commit) != 40 {
			// A test's run may name a short head; the deploy record takes a whole commit.
			commit = fmt.Sprintf("%040x", apply.RunID)
		}
		var id int64
		if err := pool.QueryRow(ctx, `insert into deploys (repo, program, commit_sha, deployed_at, source, run_id, url, recorded_by, run_completed_at, fanned_out_at)
			values (lower($1), 'delivery', $2, $3, 'delivery_run', $4, '', '{"kind":"system","id":"test"}', $3, $3) returning id`,
			settings.DeployRepo, commit, apply.CompletedAt, apply.RunID).Scan(&id); err != nil {
			t.Fatalf("record the deploy of run %d: %v", apply.RunID, err)
		}
		deployOf[apply.RunID] = id
	}
	prs, err := delivery.ListPullRequestsInWindow(ctx, pool, epoch, time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("read the pull requests: %v", err)
	}
	for _, pr := range prs {
		if pr.Repo != settings.DeployRepo {
			continue
		}
		holder := slices.IndexFunc(applies, func(apply delivery.Apply) bool { return apply.CreatedAt.After(*pr.MergedAt) })
		if holder < 0 {
			continue
		}
		merge := fmt.Sprintf("%040x", pr.Number)
		if pr.MergeCommitSHA != nil && *pr.MergeCommitSHA != "" {
			merge = *pr.MergeCommitSHA
		}
		if _, err := pool.Exec(ctx, `with attributed as (
				insert into pull_request_deploys (repo, number, merge_sha, deploy_id) values (lower($1), $2, $3, $4) returning 1
			)
			select delivery_change_log('pull_request', null::text, $1::text, $2::integer::text, $5::timestamptz, $5::timestamptz) from attributed`,
			pr.Repo, pr.Number, merge, deployOf[applies[holder].RunID], *pr.MergedAt); err != nil {
			t.Fatalf("attribute %s#%d: %v", pr.Repo, pr.Number, err)
		}
	}
}
