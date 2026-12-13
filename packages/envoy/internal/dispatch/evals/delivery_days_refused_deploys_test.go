package evals

import (
	"cmp"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/evaladapter"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/evals/ports"
)

// TestARefusedDeploysReadOfADayCostsThatDayAloneAndKeepsItsLeadTimes: a deploy repository has
// three consecutive days. Each day has one pull request of the repository, merged that day, and
// one deploy push on main, created after the merge. The production job of that deploy succeeds.
// So each day has a pull request that ships and has lead times. One day also has 50,001 more
// deploy runs on main that start that day. That is one run past the bound of a day's deploys
// read (delivery.ReadDaysDeploys). These runs have no jobs. They are re-runs of runs that a
// person dispatched before the first day: a re-run keeps the creation and the event of its run.
// So the day's CI read, which reads push runs, is not refused. And the deploy runs created from
// the first day on (delivery.ReadApplyRows, which reads the oldest 50,000) hold the deploy of each
// day. The test has three cases: that day is the middle day, the first day or the last day.
//
// readDeliveryDays reads the three days two times. The read with the apply rows given gets the
// apply rows that delivery.ReadApplyRows reads from the first day on, as a caller that read them
// once gives them. The read with no apply rows given (applyRows nil) takes known run metadata
// from its deploys read and follows any missing stored attribution by run key; that read must
// not fail. In each read, the day past the bound names one refused window: the deploy runs on
// main of the repository, with a bound of 50,000. No other day names a refused window. In the
// read with the apply rows given, the refused day loses only the zero rows of the deploy evals of
// the repository (ZeroDeliveryDay). For each day, the two reads build the same rows and items for
// the project (deliveryRead.Rows), the same zero rows (deliveryRead.zeros) and the same refused
// windows. On the refused day, each read keeps a merge-to-production row of the repository with
// n 1. That row is the lead time of the day's pull request, and no refusal drops it
// (refusedEval).
//
// A refused run listing must not hide a pull request's already recorded shipping attribution.
func TestARefusedDeploysReadOfADayCostsThatDayAloneAndKeepsItsLeadTimes(t *testing.T) {
	t.Parallel()
	first := time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC)
	days := []time.Time{first, first.AddDate(0, 0, 1), first.AddDate(0, 0, 2)}
	// The times of each day, from its midnight: its pull request opens and merges, the head commit
	// of its deploy is made, and its deploy starts and completes. The extra runs start after that.
	const opened, merged, committed, started, completed, extra = 30 * time.Minute, time.Hour, 90 * time.Minute,
		2 * time.Hour, 3 * time.Hour, 4 * time.Hour
	lead := (completed - merged).Minutes()
	// The evals whose rows of the repository a refusal of its deploys read drops (refusedEval).
	deployEvals := []string{SlugDeployFrequency, SlugDeployRunSuccess, SlugProductionDeploy, SlugStagingE2E, SlugStagingDeploy}
	for _, c := range []struct {
		name string
		over int
	}{
		{"the middle day past the bound", 1},
		{"the first day past the bound", 0},
		{"the last day past the bound", 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			ctx := t.Context()
			pool := r.database.Pool
			project := r.project
			settings := delivery.DeliverySettings{DeployRepo: alphaRepo, ProductionJobNames: []string{"production / apply"},
				StagingE2EJobName: new("staging-e2e / run"), StagingApplyJobName: new("staging / apply")}
			over := days[c.over]

			// The test database does not need a change-log row per seeded run.
			if _, err := pool.Exec(ctx, `alter table delivery_runs disable trigger delivery_runs_changed`); err != nil {
				t.Fatalf("stop logging the runs' changes: %v", err)
			}
			// The pull requests are of an issue of the project, so their rows are the project's.
			issue := project + "-1"
			if _, err := pool.Exec(ctx, `
				insert into issues (key, project_key, number, title, status, rank, priority, created_by, created_at)
				values ($1, $2, 1, 'Ship the alpha changes', 'done', '00000001', 2, '{"kind":"system","id":"refused-deploys-test"}', $3)
			`, issue, project, first.AddDate(0, 0, -1)); err != nil {
				t.Fatalf("write issue %s: %v", issue, err)
			}
			for d, day := range days {
				number, runID := d+1, int64(9_000_001+d)
				if _, err := pool.Exec(ctx, `
					insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, issue_key)
					values ($1, $2, 'feat: an alpha change', $3, 'octocat', $4, $5, $6)
				`, alphaRepo, number, fmt.Sprintf("https://github.com/%s/pull/%d", alphaRepo, number), day.Add(opened), day.Add(merged), issue); err != nil {
					t.Fatalf("seed the pull request of %s: %v", day.Format(time.DateOnly), err)
				}
				if _, err := pool.Exec(ctx, `
					insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at,
						started_at, completed_at, created_at, url, head_branch, event, conclusion)
					values ($1, $2, 'deploy', null, $3, $4, $5, $6, $5, $7, 'main', 'push', 'success')
				`, alphaRepo, runID, fmt.Sprintf("%040d", runID), day.Add(committed), day.Add(started), day.Add(completed),
					fmt.Sprintf("https://github.com/%s/actions/runs/%d", alphaRepo, runID)); err != nil {
					t.Fatalf("seed the deploy of %s: %v", day.Format(time.DateOnly), err)
				}
				if _, err := pool.Exec(ctx, `
					insert into delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion, apply_step, apply_step_conclusion)
					values ($1, $2, 'production / apply', $3, $4, 'success', null, null)
				`, alphaRepo, runID, day.Add(started), day.Add(completed)); err != nil {
					t.Fatalf("seed the production job of the deploy of %s: %v", day.Format(time.DateOnly), err)
				}
			}
			shipEvalHistory(t, r, settings, first.AddDate(0, 0, -1))
			if _, err := pool.Exec(ctx, `
				insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at,
					started_at, completed_at, created_at, url, head_branch, event, conclusion)
				select $1::text, 1 + n, 'deploy', null, lpad((1 + n)::text, 40, '0'), $4::timestamptz,
					at, at + interval '1 minute', $4::timestamptz,
					'https://github.com/' || $1::text || '/actions/runs/' || (1 + n), 'main', 'workflow_dispatch', 'success'
				from generate_series(0, $2::int) n, lateral (select $3::timestamptz + n * interval '250 milliseconds' as at) moment
			`, alphaRepo, runsPerWindowBound, over.Add(extra), first.Add(-time.Hour)); err != nil {
				t.Fatalf("seed %d more deploy runs on %s: %v", runsPerWindowBound+1, over.Format(time.DateOnly), err)
			}
			// The planner reads the tables as a database that has run its autovacuum does. Without
			// this, each case took more than 9 minutes on the build farm, and 4 seconds with it.
			if _, err := pool.Exec(ctx, `analyze delivery_runs, delivery_run_jobs`); err != nil {
				t.Fatalf("analyze the runs: %v", err)
			}

			// rowOrder orders rows by their key, and memberOrder orders items by every field, so two
			// reads compare whatever order each builds them in.
			rowOrder := func(a, b DayRow) int {
				return cmp.Or(cmp.Compare(a.EvalID, b.EvalID), cmp.Compare(a.Series, b.Series), cmp.Compare(a.DeployRepo, b.DeployRepo),
					cmp.Compare(a.Repo, b.Repo))
			}
			memberOrder := func(a, b Member) int {
				return cmp.Or(cmp.Compare(a.Family, b.Family), cmp.Compare(a.DeployRepo, b.DeployRepo), cmp.Compare(a.RowKey, b.RowKey),
					cmp.Compare(a.Repo, b.Repo), cmp.Compare(a.ShippedBy, b.ShippedBy))
			}
			sorted := func(day ProjectDay) ProjectDay {
				day.Rows = slices.SortedFunc(slices.Values(day.Rows), rowOrder)
				day.Members = slices.SortedFunc(slices.Values(day.Members), memberOrder)
				return day
			}
			keys := func(rows []DayRow) []string {
				out := make([]string, 0, len(rows))
				for _, row := range rows {
					out = append(out, slugOf(project, row.EvalID)+" "+row.Series+" "+row.DeployRepo)
				}
				slices.Sort(out)
				return out
			}
			// refusals holds what a read names refused: the deploy runs of the day past the bound,
			// and nothing on the other days.
			refusals := func(what string, reads []deliveryRead) {
				t.Helper()
				if len(reads) != len(days) {
					t.Fatalf("%s answered %d days, want %d", what, len(reads), len(days))
				}
				for i, read := range reads {
					if i != c.over {
						if len(read.refused) != 0 {
							t.Errorf("%s: %s names %v refused, want none", what, days[i].Format(time.DateOnly), read.refused)
						}
						continue
					}
					if len(read.refused) != 1 {
						t.Fatalf("%s: %s names %v refused, want the deploy runs on main of %s past a bound of %d", what,
							over.Format(time.DateOnly), read.refused, alphaRepo, runsPerWindowBound)
					}
					if window := evaladapter.DeliveryRefusedWindow(read.refused[0]); !window.From.Equal(over) || !window.To.Equal(over.AddDate(0, 0, 1)) || window.Repo != alphaRepo ||
						window.Rows != delivery.RefusedDeployRuns || window.Bound != runsPerWindowBound {
						t.Errorf("%s: %s names %s refused, want the deploy runs on main of %s in its window, past a bound of %d", what,
							over.Format(time.DateOnly), window, alphaRepo, runsPerWindowBound)
					}
				}
			}
			// leadTime holds that the refused day keeps the lead time of its pull request.
			leadTime := func(what string, read deliveryRead) {
				t.Helper()
				rows := read.Rows(project).Rows
				held := slices.IndexFunc(rows, func(row DayRow) bool {
					return row.EvalID == EvalID(project, SlugMergeToProduction) && row.DeployRepo == alphaRepo && row.Repo == alphaRepo
				})
				if held < 0 {
					t.Errorf("%s: %s holds no %s row of %s, want the lead time of its pull request; its rows are\n\t%s", what,
						over.Format(time.DateOnly), SlugMergeToProduction, alphaRepo, strings.Join(allFacts(rows), "\n\t"))
					return
				}
				if row := rows[held]; row.N != 1 || !slices.Equal(row.Samples, []float64{lead}) {
					t.Errorf("%s: %s holds %s, want n 1 and the lead time of its pull request, %g minutes", what,
						over.Format(time.DateOnly), rowFacts(row), lead)
				}
			}

			given, err := delivery.ReadApplyRows(ctx, pool, settings, first)
			if err != nil {
				t.Fatalf("read the deploy runs created from %s on: %v", first.Format(time.DateOnly), err)
			}
			if len(given.Runs) != len(days) {
				t.Fatalf("%d deploy runs were created from %s on, want the deploys of the %d days alone", len(given.Runs), first.Format(time.DateOnly), len(days))
			}
			kept := []keptRepo{{name: alphaRepo, deploys: true, since: first.AddDate(0, 0, -1)}}
			oracle, err := r.registry.readDeliveryDays(ctx, evaladapter.Settings(settings), kept, days, map[string]ports.ApplyRows{alphaRepo: evaladapter.ApplyRows(&given)})
			if err != nil {
				t.Fatalf("read the three days with the deploy runs created from %s on: %v", first.Format(time.DateOnly), err)
			}
			refusals("the read with the apply rows given", oracle)
			leadTime("the read with the apply rows given", oracle[c.over])
			for i, day := range days {
				var want []DayRow
				for _, row := range r.registry.ZeroDeliveryDay(evaladapter.Settings(settings), project, day, []string{alphaRepo}).Rows {
					if i != c.over || row.DeployRepo != alphaRepo || !slices.Contains(deployEvals, slugOf(project, row.EvalID)) {
						want = append(want, row)
					}
				}
				if got, wanted := keys(oracle[i].zeros(evaladapter.Settings(settings), project)), keys(want); !slices.Equal(got, wanted) {
					t.Errorf("the read with the apply rows given: %s: the zero rows are\n\t%s\nwant\n\t%s", day.Format(time.DateOnly),
						strings.Join(got, "\n\t"), strings.Join(wanted, "\n\t"))
				}
			}

			reads, err := r.registry.readDeliveryDays(ctx, evaladapter.Settings(settings), kept, days, nil)
			if err != nil {
				t.Fatalf("read the three days with no apply rows given: %v, want the refused day to cost that day alone", err)
			}
			refusals("the read with no apply rows given", reads)
			leadTime("the read with no apply rows given", reads[c.over])
			for i, day := range days {
				what := day.Format(time.DateOnly)
				if got, want := sorted(reads[i].Rows(project)), sorted(oracle[i].Rows(project)); !reflect.DeepEqual(got, want) {
					t.Errorf("%s: the read with no apply rows given builds the rows\n\t%s\nand the items %v\nwant the rows of the read with the apply rows given\n\t%s\nand its items %v",
						what, strings.Join(allFacts(got.Rows), "\n\t"), got.Members, strings.Join(allFacts(want.Rows), "\n\t"), want.Members)
				}
				if got, want := slices.SortedFunc(slices.Values(reads[i].zeros(evaladapter.Settings(settings), project)), rowOrder),
					slices.SortedFunc(slices.Values(oracle[i].zeros(evaladapter.Settings(settings), project)), rowOrder); !reflect.DeepEqual(got, want) {
					t.Errorf("%s: the read with no apply rows given holds the zero rows\n\t%s\nwant those of the read with the apply rows given\n\t%s",
						what, strings.Join(keys(got), "\n\t"), strings.Join(keys(want), "\n\t"))
				}
				if !reflect.DeepEqual(reads[i].refused, oracle[i].refused) {
					t.Errorf("%s: the read with no apply rows given names %v refused, want %v, as the read with the apply rows given names",
						what, reads[i].refused, oracle[i].refused)
				}
			}
		})
	}
}
