package delivery

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestAWindowsCIRowsHoldItsChecksRunAndTheRunsJob(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	base := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)
	settings := DeliverySettings{DeployRepo: waitingRepo, ProductionJobNames: []string{waitingJob}, ProductionApplyStepName: new(waitingStep)}
	names := settings.Production().JudgedJobNames()
	days := []time.Time{base.AddDate(0, 0, 2), base.AddDate(0, 0, 3), base.AddDate(0, 0, 4)}
	if _, err := pool.Exec(ctx, `
		insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at,
			started_at, completed_at, created_at, url, head_branch, event, conclusion)
		select $1::text, 10000 + n, 'pr_checks', n::int, lpad(n::text, 40, '0'), day,
			day, day + interval '10 minutes', day,
			'https://github.com/' || $1::text || '/actions/runs/' || (10000 + n), 'feature/checks', 'pull_request', 'success'
		from unnest($2::timestamptz[]) with ordinality as days(day, n)
	`, settings.DeployRepo, days); err != nil {
		t.Fatalf("seed the days' PR-checks runs: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion)
		select repo, run_id, 'test / unit', started_at, completed_at, 'success'
		from delivery_runs where repo = $1 and kind = 'pr_checks'
	`, settings.DeployRepo); err != nil {
		t.Fatalf("seed the days' PR-checks jobs: %v", err)
	}

	for i, day := range days {
		want, err := ReadCIRows(ctx, pool, settings.DeployRepo, day, day.AddDate(0, 0, 1), names)
		if err != nil {
			t.Fatalf("%s: ReadCIRows: %v", day, err)
		}
		id := int64(10001 + i)
		if len(want.Checks.Runs) != 1 || want.Checks.Runs[0].RunID != id || len(want.Checks.Jobs[id]) != 1 {
			t.Fatalf("%s: the window's checks = %+v, want seeded run %d and its job", day, want.Checks, id)
		}
	}
}

func TestAWindowsRunReadsSendTheProductionBound(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := DeliverySettings{DeployRepo: waitingRepo, ProductionJobNames: []string{waitingJob}, ProductionApplyStepName: new(waitingStep)}
	names := settings.Production().JudgedJobNames()
	days := []time.Time{time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC), time.Date(2024, 6, 2, 0, 0, 0, 0, time.UTC)}
	end := days[1].AddDate(0, 0, 1)
	second := days[1].Add(2 * time.Hour)
	if _, err := pool.Exec(ctx, `
		insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at,
			started_at, completed_at, created_at, url, head_branch, event, conclusion)
		values ($1, 5000001, 'pr_checks', 7, lpad('5000001', 40, '0'), $2, $2, $2::timestamptz + interval '10 minutes', $2,
			'https://github.com/' || $1 || '/actions/runs/5000001', 'feature/y', 'pull_request', 'success'),
		($1, 5000002, 'deploy', null, lpad('5000002', 40, '0'), $2, $2, $2::timestamptz + interval '1 hour', $2,
			'https://github.com/' || $1 || '/actions/runs/5000002', 'main', 'push', 'success')
	`, settings.DeployRepo, second); err != nil {
		t.Fatalf("seed the second day's runs: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion, apply_step, apply_step_conclusion)
		values ($1, 5000001, 'test / unit', $2, $2::timestamptz + interval '10 minutes', 'success', null, null),
		($1, 5000002, $3, $2, $2::timestamptz + interval '1 hour', 'success', $4, 'success')
	`, settings.DeployRepo, second, waitingJob, waitingStep); err != nil {
		t.Fatalf("seed the second day's jobs: %v", err)
	}

	wantCI, err := ReadCIRows(ctx, pool, settings.DeployRepo, days[1], end, names)
	if err != nil {
		t.Fatal(err)
	}
	if len(wantCI.Checks.Runs) != 1 || len(wantCI.Deploys.Runs) != 1 {
		t.Fatalf("the second day's own read holds %d check runs and %d deploys, want one of each", len(wantCI.Checks.Runs), len(wantCI.Deploys.Runs))
	}
	wantDeploys, err := ReadDeploys(ctx, pool, settings, days[1], end)
	if err != nil {
		t.Fatal(err)
	}
	if len(wantDeploys.Started.Runs) != 1 || len(wantDeploys.Applies) != 1 {
		t.Fatalf("the second day's own read holds %d deploy runs and %d applies, want one of each", len(wantDeploys.Started.Runs), len(wantDeploys.Applies))
	}

	statements := &storetest.StatementArgsRecorder{}
	traced := storetest.Traced(t, pool, statements, nil)
	if _, err := ReadCIRows(ctx, traced, settings.DeployRepo, days[0], days[1], names); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadDeploys(ctx, traced, settings, days[0], days[1]); err != nil {
		t.Fatal(err)
	}
	sent := statements.Matching("delivery_runs", "started_at >= $3 and started_at < $4")
	if len(sent) != 3 {
		t.Errorf("the exported reads sent %d reads of one window's runs, want 3", len(sent))
	}
	for _, statement := range sent {
		if got := statement.Args[len(statement.Args)-1]; got != maxRunsPerWindow {
			t.Errorf("a read of one window's runs is limited to %v runs, want %d:\n%s", got, maxRunsPerWindow, statement.SQL)
		}
	}
}
