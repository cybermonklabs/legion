package evals

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/evaladapter"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/evals/ports"
)

// runsPerWindowBound is delivery's maxRunsPerWindow, the most PR-checks runs ReadCIDays answers for
// one day of one repository: one run past it refuses the day.
const runsPerWindowBound = 50_000

// TestARefusedCIReadOfADayWritesNoRowOfItsCIEvalsAndEveryRowOfTheNextDay: a deploy repository holds
// one PR-checks run past the bound of a day's CI read on the first of two days, and one PR-checks
// run and one deploy push on the second. readDeliveryDays, over the real ReadCIDays, fails nothing:
// it names the first day's PR-checks window refused, and the first day's read of the repository
// holds no CI run, no push and no deploy and is marked ciRefused (DeliveryDay.refuse,
// DeliveryDay.ciRefused). Its zero rows hold none keyed by the repository of pr-ci or of the evals
// the refusal drops (refusedEval); the second day keeps its runs and every zero row. The two days'
// rows written together leave eval_days holding no pr-ci row of the repository on the first day,
// every row of the second, and nothing else. Red where readDeliveryDays drops any one of its three
// steps for a refused CI day: naming the window in the day's read, refusing the repository's day by
// it, and marking that day ciRefused (no other test of this package fails without it, since
// TestARefusedCIDayReadsNoDataForTheEvalsItsRunsCount builds its DeliveryDay by hand).
func TestARefusedCIReadOfADayWritesNoRowOfItsCIEvalsAndEveryRowOfTheNextDay(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := t.Context()
	pool := r.database.Pool
	project := r.project
	settings := delivery.DeliverySettings{DeployRepo: alphaRepo, ProductionJobNames: []string{"production / apply"},
		StagingE2EJobName: new("staging-e2e / run"), StagingApplyJobName: new("staging / apply")}
	first := time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)
	second := first.AddDate(0, 0, 1)
	days := []time.Time{first, second}

	// The test database does not need a change-log row per seeded run.
	if _, err := pool.Exec(ctx, `alter table delivery_runs disable trigger delivery_runs_changed`); err != nil {
		t.Fatalf("stop logging the runs' changes: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at,
			started_at, completed_at, created_at, url, head_branch, event, conclusion)
		select $1::text, 1 + n, 'pr_checks', (n % 1000)::int + 1,
			lpad((1 + n)::text, 40, '0'), at, at, at + interval '1 minute', at,
			'https://github.com/' || $1::text || '/actions/runs/' || (1 + n), 'feature/x', 'pull_request', 'success'
		from generate_series(0, $2::int) n, lateral (select $3::timestamptz + n * interval '500 milliseconds' as at) moment
	`, alphaRepo, runsPerWindowBound, first.Add(time.Minute)); err != nil {
		t.Fatalf("seed %d PR-checks runs on the first day: %v", runsPerWindowBound+1, err)
	}
	at := second.Add(2 * time.Hour)
	if _, err := pool.Exec(ctx, `
		insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at,
			started_at, completed_at, created_at, url, head_branch, event, conclusion)
		values ($1, 5000001, 'pr_checks', 7, lpad('5000001', 40, '0'), $2, $2, $2::timestamptz + interval '10 minutes', $2,
			'https://github.com/' || $1 || '/actions/runs/5000001', 'feature/y', 'pull_request', 'success'),
		($1, 5000002, 'deploy', null, lpad('5000002', 40, '0'), $2, $2, $2::timestamptz + interval '1 hour', $2,
			'https://github.com/' || $1 || '/actions/runs/5000002', 'main', 'push', 'success')
	`, alphaRepo, at); err != nil {
		t.Fatalf("seed the second day's runs: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion, apply_step, apply_step_conclusion)
		values ($1, 5000001, 'test / unit', $2, $2::timestamptz + interval '10 minutes', 'success', null, null),
		($1, 5000002, 'production / apply', $2, $2::timestamptz + interval '1 hour', 'success', null, null)
	`, alphaRepo, at); err != nil {
		t.Fatalf("seed the second day's jobs: %v", err)
	}

	reads, err := r.registry.readDeliveryDays(ctx, evaladapter.Settings(settings), []keptRepo{{name: alphaRepo, deploys: true, since: first.AddDate(0, 0, -1)}}, days, nil)
	if err != nil {
		t.Fatalf("read the two days: %v, want no refusal to fail the read", err)
	}
	if len(reads) != len(days) || len(reads[0].days) != 2 || len(reads[1].days) != 2 {
		t.Fatalf("the read answered %d days, want %d, each read alone and with %s", len(reads), len(days), alphaRepo)
	}
	refusedCI := slices.IndexFunc(reads[0].refused, func(view ports.RefusedWindow) bool {
		window := evaladapter.DeliveryRefusedWindow(view)
		return window.Repo == alphaRepo && window.Rows == delivery.RefusedPRChecksRuns
	})
	if refusedCI < 0 {
		t.Fatalf("the first day names %v refused, want the PR-checks runs of %s past a bound of %d", reads[0].refused, alphaRepo, runsPerWindowBound)
	}
	if bound := reads[0].refused[refusedCI].Bound(); bound != runsPerWindowBound {
		t.Fatalf("the refusal names a bound of %d, but the seed put one run past %d", bound, runsPerWindowBound)
	}
	if len(reads[1].refused) != 0 {
		t.Errorf("the second day names %v refused, want none", reads[1].refused)
	}
	refused, answered := reads[0].days[1], reads[1].days[1]
	if refused.deployRepo != alphaRepo || !refused.ciRefused || refused.refused == nil ||
		len(refused.checks) != 0 || len(refused.pushes) != 0 || len(refused.deploys) != 0 {
		t.Errorf("the first day of %s: ciRefused %t, refused by %v, %d checks, %d pushes, %d deploys; want it refused by its CI window with none",
			refused.deployRepo, refused.ciRefused, refused.refused, len(refused.checks), len(refused.pushes), len(refused.deploys))
	}
	if answered.ciRefused || answered.refused != nil || len(answered.checks) != 1 {
		t.Errorf("the second day of %s: ciRefused %t, refused by %v, %d checks; want it answered with its one PR-checks run",
			answered.deployRepo, answered.ciRefused, answered.refused, len(answered.checks))
	}

	ciEvals := []string{SlugPRCI, SlugDeployFrequency, SlugDeployRunSuccess, SlugProductionDeploy, SlugStagingE2E, SlugStagingDeploy}
	keys := func(rows []DayRow) []string {
		out := make([]string, 0, len(rows))
		for _, row := range rows {
			out = append(out, slugOf(project, row.EvalID)+" "+row.Series+" "+row.DeployRepo)
		}
		slices.Sort(out)
		return out
	}
	written := make([]ProjectDay, len(days))
	for i, day := range days {
		var want []DayRow
		for _, row := range r.registry.ZeroDeliveryDay(evaladapter.Settings(settings), project, day, []string{alphaRepo}).Rows {
			if day.Equal(second) || row.DeployRepo != alphaRepo || !slices.Contains(ciEvals, slugOf(project, row.EvalID)) {
				want = append(want, row)
			}
		}
		zeros := reads[i].zeros(evaladapter.Settings(settings), project)
		if got, wanted := keys(zeros), keys(want); !slices.Equal(got, wanted) {
			t.Errorf("%s: the zero rows are\n\t%s\nwant\n\t%s", day.Format(time.DateOnly), strings.Join(got, "\n\t"), strings.Join(wanted, "\n\t"))
		}
		written[i] = reads[i].Rows(project).WithZeros(zeros)
	}
	if err := r.registry.writeProjectDays(ctx, deliveryFamily, written, testBuild, false); err != nil {
		t.Fatalf("write the two days: %v", err)
	}
	for i, day := range days {
		ciRows := r.count(t, `select count(*) from eval_days where project_key = $1 and eval_id = $2 and deploy_repo = $3 and day = $4`,
			project, EvalID(project, SlugPRCI), alphaRepo, day)
		stored := r.count(t, `select count(*) from eval_days where project_key = $1 and day = $2`, project, day)
		if day.Equal(first) && ciRows != 0 {
			t.Errorf("%s: eval_days holds %d pr-ci rows of %s, whose CI read was refused, want none", day.Format(time.DateOnly), ciRows, alphaRepo)
		}
		if day.Equal(second) && ciRows == 0 {
			t.Errorf("%s: eval_days holds no pr-ci row of %s, want the answered day's", day.Format(time.DateOnly), alphaRepo)
		}
		if stored != len(written[i].Rows) {
			t.Errorf("%s: eval_days holds %d rows, want the %d written", day.Format(time.DateOnly), stored, len(written[i].Rows))
		}
	}
}
