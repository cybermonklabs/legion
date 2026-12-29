package delivery

import (
	"cmp"
	"context"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// If this test fails because it is brittle, delete it.
func TestAWindowsReadAnswersWhatItsTwoReadsAnswer(t *testing.T) {
	t.Parallel()
	var bounded, windows, shippedAfterEnd, read atomic.Int64
	t.Run("seeds", func(t *testing.T) {
		for first := uint64(0); first < windowReadSeeds; first += windowReadShard {
			last := min(first+windowReadShard, windowReadSeeds) - 1
			t.Run(fmt.Sprintf("seeds %d to %d", first, last), func(t *testing.T) {
				t.Parallel()
				pool, ctx := deliveryTestPool(t)
				for seed := first; seed <= last; seed++ {
					counts := checkWindowReadsOverAHistory(t, ctx, pool, seed)
					windows.Add(counts.windows)
					bounded.Add(counts.bounded)
					shippedAfterEnd.Add(counts.shippedAfterEnd)
					read.Add(1)
				}
			})
		}
	})
	if read.Load() != windowReadSeeds {
		return
	}
	if bounded.Load() == 0 {
		t.Fatalf("none of %d windows read fewer apply runs than every apply run, so the bound was never tested", windows.Load())
	}
	if shippedAfterEnd.Load() == 0 {
		t.Fatalf("no pull request of any of %d windows, nor of their earlier rows, is first shipped by a run created after the window's end, so the bound that keeps those runs was never tested", windows.Load())
	}
	t.Logf("%d windows, %d of them reading fewer apply runs than every apply run, %d pull requests first shipped by a run created after their window's end",
		windows.Load(), bounded.Load(), shippedAfterEnd.Load())
}

const windowReadSeeds = 24

const windowReadShard = 3

type windowReadCounts struct {
	windows, bounded, shippedAfterEnd int64
}

func checkWindowReadsOverAHistory(t *testing.T, ctx context.Context, pool *store.Pool, seed uint64) windowReadCounts {
	t.Helper()
	base := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)
	settings := DeliverySettings{DeployRepo: waitingRepo, ProductionJobNames: []string{waitingJob}, ProductionApplyStepName: new(waitingStep)}
	production := settings.Production()
	judged := production.JudgedJobNames()
	var counts windowReadCounts
	random := rand.New(rand.NewPCG(seed, 2916))
	seedWindowHistory(t, ctx, pool, random, base)
	attributeLinearHistory(t, ctx, pool, waitingRepo, production)
	truth := readWindowTruth(t, ctx, pool, production)
	ends := []time.Time{base.Add(15 * 24 * time.Hour)}
	for range 3 {
		ends = append(ends, base.Add(time.Duration(2*24*60+random.IntN(10*24*60))*time.Minute))
	}
	for _, to := range ends {
		from := to.Add(-time.Duration(24*60+random.IntN(3*24*60)) * time.Minute)
		label := fmt.Sprintf("seed %d, [%s, %s)", seed, from.Format(time.RFC3339), to.Format(time.RFC3339))
		wantMerged, err := ReadMergedRows(ctx, pool, settings, from, to)
		if err != nil {
			t.Fatalf("%s: ReadMergedRows: %v", label, err)
		}
		wantDeploys, err := ReadDeploys(ctx, pool, settings, from, to)
		if err != nil {
			t.Fatalf("%s: ReadDeploys: %v", label, err)
		}
		for _, failedJobs := range []bool{false, true} {
			label := label + ", failed jobs " + strconv.FormatBool(failedJobs)
			merged, deploys, err := ReadWindowRows(ctx, pool, settings, from, to, failedJobs, true)
			if err != nil {
				t.Fatalf("%s: ReadWindowRows: %v", label, err)
			}
			counts.windows++
			if !reflect.DeepEqual(merged.PullRequests, wantMerged.PullRequests) {
				t.Fatalf("%s: the pull requests differ from ReadMergedRows'", label)
			}
			if !reflect.DeepEqual(deploys, wantDeploys) {
				t.Fatalf("%s: the deploys differ from ReadDeploys':\n got:  %+v\n want: %+v", label, deploys, wantDeploys)
			}
			cut := len(merged.ApplyRuns)
			if cut > len(wantMerged.ApplyRuns) || !reflect.DeepEqual(merged.ApplyRuns, wantMerged.ApplyRuns[:cut]) {
				t.Fatalf("%s: the apply runs %v are not the first of every apply run %v", label, runIDsOf(merged.ApplyRuns), runIDsOf(wantMerged.ApplyRuns))
			}
			for _, run := range wantMerged.ApplyRuns[cut:] {
				if !run.Created().After(to) {
					t.Fatalf("%s: apply run %d, created %s, is left out though created by the window's end", label, run.RunID, run.Created().Format(time.RFC3339))
				}
			}
			if cut < len(wantMerged.ApplyRuns) {
				counts.bounded++
			}
			for _, run := range merged.ApplyRuns {
				want := slices.DeleteFunc(slices.Clone(truth.jobs[run.RunID]), func(job DeliveryRunJob) bool {
					failed := job.Conclusion != nil && *job.Conclusion == DeliveryJobConclusionFailure
					return !slices.Contains(judged, job.Name) && !(failedJobs && failed)
				})
				if got, held := merged.ApplyJobs[run.RunID]; len(want) == 0 && held || len(want) > 0 && !reflect.DeepEqual(got, want) {
					t.Fatalf("%s: apply run %d's jobs = %v, want %v", label, run.RunID, jobNames(got), jobNames(want))
				}
			}
			if got, want := shippedIDs(deploys.ShippedBy(merged.PullRequests)), shippedIDs(wantDeploys.ShippedBy(wantMerged.PullRequests)); !reflect.DeepEqual(got, want) {
				t.Fatalf("%s: by the stored attribution (Deploys.ShippedBy) the deploys ship %v, and the two reads' deploys ship %v", label, got, want)
			}
			counts.shippedAfterEnd += int64(truth.check(t, label, settings, from, to, merged, deploys))

			bare, none, err := ReadWindowRows(ctx, pool, settings, from, to, failedJobs, false)
			if err != nil {
				t.Fatalf("%s: ReadWindowRows without deploys: %v", label, err)
			}
			if !reflect.DeepEqual(none, Deploys{}) {
				t.Fatalf("%s: the read without deploys answers the deploys %+v, want none", label, none)
			}
			if !reflect.DeepEqual(bare, merged) {
				t.Fatalf("%s: the read without deploys answers %d pull requests and the apply runs %v, want the read with them's %d and %v",
					label, len(bare.PullRequests), runIDsOf(bare.ApplyRuns), len(merged.PullRequests), runIDsOf(merged.ApplyRuns))
			}
		}
	}
	return counts
}

type windowTruth struct {
	runs    []DeliveryRun
	jobs    map[int64][]DeliveryRunJob
	applies []Apply
	prs     []DeliveryPullRequest
}

func readWindowTruth(t *testing.T, ctx context.Context, pool *store.Pool, production Production) windowTruth {
	t.Helper()
	epoch, end := time.Unix(0, 0), time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
	runs, err := listRuns(ctx, pool, waitingRepo, DeliveryRunKindDeploy, "main", epoch)
	if err != nil {
		t.Fatalf("read every deploy run on main: %v", err)
	}
	jobs, err := listEveryRunJobForRuns(ctx, pool, waitingRepo, runIDsOf(runs))
	if err != nil {
		t.Fatalf("read every job of every deploy run: %v", err)
	}
	prs, err := ListPullRequestsInWindow(ctx, pool, epoch, end)
	if err != nil {
		t.Fatalf("read every pull request: %v", err)
	}
	return windowTruth{runs: runs, jobs: jobs, applies: ProductionApplies(runs, jobs, production).Applies, prs: prs}
}

func (h windowTruth) check(t *testing.T, label string, settings DeliverySettings, from, to time.Time, merged MergedRows, deploys Deploys) int {
	t.Helper()
	id := func(pr DeliveryPullRequest) string { return pr.Repo + "#" + strconv.Itoa(pr.Number) }
	var started []DeliveryRun
	for _, run := range h.runs {
		if !run.StartedAt.Before(from) && run.StartedAt.Before(to) {
			started = append(started, run)
		}
	}
	slices.SortFunc(started, func(a, b DeliveryRun) int {
		return cmp.Or(a.StartedAt.Compare(b.StartedAt), cmp.Compare(a.RunID, b.RunID))
	})
	if got, want := runIDsOf(deploys.Started.Runs), runIDsOf(started); !slices.Equal(got, want) {
		t.Fatalf("%s: the window's runs = %v, want the deploy runs on main started in it, %v", label, got, want)
	}
	wantApplies := ProductionApplies(started, h.jobs, settings.Production()).Applies
	if !slices.Equal(deploys.Applies, wantApplies) {
		t.Fatalf("%s: the window's deploys = %+v, want those judged from every job, %+v", label, deploys.Applies, wantApplies)
	}
	var wantWindow, gotWindow []string
	for _, pr := range h.prs {
		if !pr.MergedAt.Before(from) && pr.MergedAt.Before(to) {
			wantWindow = append(wantWindow, id(pr))
		}
	}
	read := map[string]bool{}
	for _, pr := range merged.PullRequests {
		gotWindow = append(gotWindow, id(pr))
		read[id(pr)] = true
	}
	if !slices.Equal(gotWindow, wantWindow) {
		t.Fatalf("%s: the window's pull requests = %v, want those stored as merged in it, %v", label, gotWindow, wantWindow)
	}
	for _, pr := range deploys.Earlier {
		read[id(pr)] = true
	}
	deployIDs := map[int64]bool{}
	for _, apply := range wantApplies {
		deployIDs[apply.RunID] = true
	}
	applyRunIDs := map[int64]bool{}
	for _, run := range merged.ApplyRuns {
		applyRunIDs[run.RunID] = true
	}
	appliesByRun := map[int64]Apply{}
	for _, apply := range h.applies {
		appliesByRun[apply.RunID] = apply
	}
	wantShipped, afterEnd := map[int64][]string{}, 0
	for _, pr := range h.prs {
		if pr.Deploy == nil || pr.Deploy.RunID == nil {
			continue
		}
		apply := appliesByRun[*pr.Deploy.RunID]
		if deployIDs[apply.RunID] {
			if !read[id(pr)] {
				t.Fatalf("%s: %s is first shipped by deploy run %d of the window and is in neither the window's pull requests nor the earlier rows", label, id(pr), apply.RunID)
			}
			wantShipped[apply.RunID] = append(wantShipped[apply.RunID], id(pr))
		}
		if read[id(pr)] && apply.CreatedAt.After(to) {
			afterEnd++
			if !applyRunIDs[apply.RunID] {
				t.Fatalf("%s: run %d, created %s after the window's end, first ships %s and is not among the apply runs read", label, apply.RunID, apply.CreatedAt.Format(time.RFC3339), id(pr))
			}
		}
	}
	gotShipped := shippedIDs(deploys.ShippedBy(merged.PullRequests))
	for _, ids := range gotShipped {
		slices.Sort(ids)
	}
	for _, ids := range wantShipped {
		slices.Sort(ids)
	}
	if !reflect.DeepEqual(gotShipped, wantShipped) {
		t.Fatalf("%s: the deploys ship %v, want what each ships first among every stored pull request, %v", label, gotShipped, wantShipped)
	}
	return afterEnd
}

// If this test fails because it is brittle, delete it.
func TestTheWindowsRunsReadIsBoundedThroughItsIndexes(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedAYearOfDeployRuns(t, ctx, pool)
	connection, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the plan: %v", err)
	}
	defer connection.Release()
	window := struct{ parameters, literals []string }{
		[]string{"text", "timestamptz", "timestamptz", "text[]", "text", "integer"},
		[]string{"'acme/deploy'", "now() - interval '84 days'", "now()", "array['production']", "null", "50000"},
	}
	days := struct{ parameters, literals []string }{
		[]string{"text", "timestamptz[]", "timestamptz[]", "text[]", "text", "integer"},
		[]string{"'acme/deploy'", "array[now() - interval '84 days', now() - interval '40 days']",
			"array[now() - interval '83 days', now() - interval '39 days']", "array['production']", "null", "50000"},
	}
	for _, read := range []struct {
		name, statement      string
		parameters, literals []string
		start                string
		indexes              map[string][]string
	}{
		{"window_apply_runs", windowApplyRunsQuery, window.parameters, window.literals, "$2",
			map[string][]string{"delivery_runs_kind_created_or_started": {">=", "<="}}},
		{"window_runs", windowRunsQuery, window.parameters, window.literals, "$2",
			map[string][]string{"delivery_runs_kind_created_or_started": {">=", "<="}, "delivery_runs_kind_started_at": {">=", "<"}}},
		{"days_runs", daysRunsQuery, days.parameters, days.literals, "from_at",
			map[string][]string{"delivery_runs_kind_created_or_started": {">=", "<="}, "delivery_runs_kind_started_at": {">=", "<"}}},
	} {
		plan := explaintest.GenericPlan(t, ctx, connection, read.name, read.statement, read.parameters, read.literals,
			"set local enable_seqscan = off", "set local enable_bitmapscan = off")
		if explaintest.SeqScansRelation(t, plan, "delivery_runs") {
			t.Fatalf("%s scans delivery_runs whole:\n%s", read.name, plan)
		}
		scans := explaintest.IndexScans(t, plan)
		for _, scan := range scans {
			if scan.Relation == "delivery_runs" && scan.Cond == "" {
				t.Fatalf("%s reads delivery_runs through %s with no index condition:\n%s", read.name, scan, plan)
			}
		}
		for _, bitmap := range explaintest.BitmapHeapScans(t, plan, "delivery_runs") {
			for _, index := range bitmap.BitmapIndexScans {
				if index.IndexCond == "" {
					t.Fatalf("%s reads delivery_runs through a bitmap of %s with no index condition:\n%s", read.name, index, plan)
				}
			}
		}
		for index, bounds := range read.indexes {
			found := slices.ContainsFunc(scans, func(scan explaintest.IndexScan) bool {
				if scan.Relation != "delivery_runs" || scan.Index != index || !strings.Contains(scan.Cond, read.start) {
					return false
				}
				for _, bound := range bounds {
					if !strings.Contains(scan.Cond, bound) {
						return false
					}
				}
				return true
			})
			if !found {
				t.Fatalf("%s reads %v, want delivery_runs through %s from the window's start bounded by %q:\n%s", read.name, scans, index, bounds, plan)
			}
		}
		t.Logf("%s reads %v", read.name, scans)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheDaysRunsReadBuildsEachDaysListOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const runs = 60
	if _, err := pool.Exec(ctx, `
		insert into delivery_runs (repo, run_id, kind, head_sha, head_commit_at, started_at, created_at, url, head_branch, event)
		select 'acme/deploy', n, 'deploy', lpad(n::text, 40, '0'), at - interval '5 minutes', at, at,
			'https://github.com/acme/deploy/actions/runs/' || n, 'main', 'push'
		from generate_series(1, $1::int) n, lateral (select timestamptz '2026-11-01 00:00:00+00' + n * interval '6 hours' as at) moment
	`, runs); err != nil {
		t.Fatalf("seed the deploy runs: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion)
		select repo, run_id, 'production', started_at, started_at + interval '20 minutes', 'failure'
		from delivery_runs where repo = 'acme/deploy'
	`); err != nil {
		t.Fatalf("seed the runs' failed production jobs: %v", err)
	}
	var days []time.Time
	for day := range 15 {
		days = append(days, time.Date(2026, 11, 1+day, 0, 0, 0, 0, time.UTC))
	}
	from, to, err := dayWindows(days)
	if err != nil {
		t.Fatal(err)
	}
	args := []any{"acme/deploy", from, to, []string{"production"}, (*string)(nil), maxRunsPerWindow + 1}
	control := `
		select ` + RunColumns + `, null::integer[], null::integer[]
		from delivery_runs r
		where r.repo = $1 and r.kind = 'deploy' and r.head_branch = 'main' and r.run_id in (
			select run_id from (` + daysRunsListed + `) listed
		)
		order by ` + runCreatedAt + `, r.run_id`
	readsAgain := func(statement, mode string) (again []string, outline string) {
		plan := explaintest.ExplainAfter(t, ctx, pool, nil, explaintest.Statement{SQL: statement, Args: args}, mode, "json")
		for _, node := range explaintest.Nodes(t, plan) {
			switch {
			case node.Type == "Function Scan" && node.Loops > 1:
				again = append(again, fmt.Sprintf("%s ran %.0f times", node, node.Loops))
			case node.Relation == "delivery_run_jobs" && node.Loops > float64(runs*len(days)):
				again = append(again, fmt.Sprintf("%s ran %.0f times, more than %d runs a day for %d days", node, node.Loops, runs, len(days)))
			}
		}
		return again, explaintest.Outline(t, plan)
	}
	for _, mode := range explaintest.PlanCacheModes {
		if again, outline := readsAgain(daysRunsQuery, mode); len(again) > 0 {
			t.Errorf("under %s the read of the days' runs builds the days' lists again for each run: %v\n%s", mode, again, outline)
		}
	}
	again, outline := readsAgain(control, "force_custom_plan")
	if len(again) == 0 {
		t.Fatalf("the control, the days' lists inside the IN, reads nothing again under the custom plan, so the check cannot fail:\n%s", outline)
	}
	t.Logf("the control reads again: %v", again)
	answered := func(statement string) []int64 {
		rows, err := pool.Query(ctx, statement, args...)
		if err != nil {
			t.Fatalf("read the days' runs: %v", err)
		}
		defer rows.Close()
		var ids []int64
		for rows.Next() {
			var applyDays, startedDays []int32
			run, err := scanRun(rows, &applyDays, &startedDays)
			if err != nil {
				t.Fatalf("read the days' runs: %v", err)
			}
			ids = append(ids, run.RunID)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the days' runs: %v", err)
		}
		return ids
	}
	if got, want := answered(daysRunsQuery), answered(control); len(got) != runs || !slices.Equal(got, want) {
		t.Errorf("the read answers runs %v; its control answers %v, of %d runs", got, want, runs)
	}
}

func seedAYearOfDeployRuns(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		insert into delivery_runs (repo, run_id, kind, head_sha, head_commit_at, started_at, created_at, url, head_branch, event)
		select 'acme/deploy', n, 'deploy', lpad(n::text, 40, '0'), at - interval '5 minutes', at, at,
			'https://github.com/acme/deploy/actions/runs/' || n, 'main', 'push'
		from generate_series(1, 4000) n, lateral (select now() - interval '365 days' + n * interval '2 hours' as at) moment
	`); err != nil {
		t.Fatalf("seed the deploy runs: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion)
		select repo, run_id, job.name, started_at, started_at + interval '20 minutes', 'success'
		from delivery_runs, (values ('production'), ('build')) job(name)
		where repo = 'acme/deploy'
	`); err != nil {
		t.Fatalf("seed the runs' jobs: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze delivery_runs, delivery_run_jobs`); err != nil {
		t.Fatalf("analyze the seeded runs: %v", err)
	}
}

func TestTheEarlierPullRequestsAreTheDeployRepositorysThatTheWindowsDeploysShipped(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	from := time.Date(2024, 5, 10, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	settings := DeliverySettings{DeployRepo: waitingRepo, ProductionJobNames: []string{waitingJob}, ProductionApplyStepName: new(waitingStep)}
	runs := []waitingRun{
		{id: 1, branch: "main", head: from.Add(-49 * time.Hour), created: new(from.Add(-48 * time.Hour)),
			started: from.Add(-48 * time.Hour), done: from.Add(-47 * time.Hour), result: DeliveryJobConclusionSuccess},
		{id: 2, branch: "main", head: from.Add(30 * time.Minute), created: new(from.Add(time.Hour)),
			started: from.Add(time.Hour), done: from.Add(2 * time.Hour), result: DeliveryJobConclusionSuccess},
	}
	seedWaitingHistory(t, ctx, pool, runs, []waitingPR{
		{waitingRepo, 1, from.Add(-30 * time.Hour)},
		{waitingRepo, 2, from.Add(-72 * time.Hour)},
		{waitingRepo, 3, from.Add(-20 * time.Hour)},
		{waitingRepo, 4, from.Add(30 * time.Minute)},
		{"acme/other", 1, from.Add(-10 * time.Hour)},
	})
	attributeLinearHistory(t, ctx, pool, waitingRepo, settings.Production())
	if _, err := pool.Exec(ctx, `delete from pull_request_deploys where repo = lower($1) and number = 3`, waitingRepo); err != nil {
		t.Fatalf("leave %s#3 waiting: %v", waitingRepo, err)
	}
	attributeToRun(t, ctx, pool, "acme/other", 1, 2)

	merged, deploys, err := ReadWindowRows(ctx, pool, settings, from, to, false, true)
	if err != nil {
		t.Fatalf("ReadWindowRows: %v", err)
	}
	if len(deploys.Applies) != 1 || deploys.Applies[0].RunID != 2 {
		t.Fatalf("the window's deploys = %+v, want run 2 alone", deploys.Applies)
	}
	if earlier := deploys.Earlier; len(earlier) != 1 || earlier[0].Repo != waitingRepo || earlier[0].Number != 1 ||
		earlier[0].Deploy == nil || earlier[0].Deploy.RunID == nil || *earlier[0].Deploy.RunID != 2 {
		t.Fatalf("the earlier pull requests are %v, want %s#1 alone, with run 2's deploy: none another deploy shipped, none still waiting and none of another repository",
			pullRequestIDs(earlier), waitingRepo)
	}
	if got, want := shippedIDs(deploys.ShippedBy(merged.PullRequests)), map[int64][]string{2: {waitingRepo + "#4", waitingRepo + "#1"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the deploys ship %v, want %v", got, want)
	}
	own, err := ReadDeploys(ctx, pool, settings, from, to)
	if err != nil {
		t.Fatalf("ReadDeploys: %v", err)
	}
	if !reflect.DeepEqual(own, deploys) {
		t.Fatalf("ReadDeploys answers %+v, want the window's read's %+v", own, deploys)
	}
	day, err := ReadDaysDeploys(ctx, pool, settings, []time.Time{from}, true)
	if err != nil {
		t.Fatalf("ReadDaysDeploys: %v", err)
	}
	if day.Refused[0] != nil || !reflect.DeepEqual(day.Deploys[0], deploys) {
		t.Fatalf("ReadDaysDeploys answers %+v, refused %v, want the window's read's %+v", day.Deploys[0], day.Refused[0], deploys)
	}
}

func TestAPullRequestMergedLongBeforeAWindowIsInItsEarlierWhenItsDeployIsThere(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	from := time.Date(2024, 5, 10, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	settings := DeliverySettings{DeployRepo: waitingRepo, ProductionJobNames: []string{waitingJob}, ProductionApplyStepName: new(waitingStep)}
	runs := []waitingRun{
		{id: 1, branch: "main", head: from.Add(-25 * time.Hour), created: new(from.Add(-24 * time.Hour)),
			started: from.Add(-24 * time.Hour), done: from.Add(-23 * time.Hour), result: DeliveryJobConclusionSuccess},
		{id: 2, branch: "main", head: from.Add(30 * time.Minute), created: new(from.Add(time.Hour)),
			started: from.Add(time.Hour), done: from.Add(2 * time.Hour), result: DeliveryJobConclusionSuccess},
	}
	seedWaitingHistory(t, ctx, pool, runs, []waitingPR{{waitingRepo, 1, from.Add(-72 * time.Hour)}})
	attributeLinearHistory(t, ctx, pool, waitingRepo, settings.Production())
	attributeToRun(t, ctx, pool, waitingRepo, 1, 2)

	shipsOne := func(t *testing.T, read string, deploys Deploys, window []DeliveryPullRequest) {
		t.Helper()
		if len(deploys.Applies) != 1 || deploys.Applies[0].RunID != 2 {
			t.Fatalf("%s: the window's deploys = %+v, want run 2 alone", read, deploys.Applies)
		}
		if earlier := deploys.Earlier; len(earlier) != 1 || earlier[0].Number != 1 || earlier[0].Deploy == nil ||
			earlier[0].Deploy.RunID == nil || *earlier[0].Deploy.RunID != 2 {
			t.Fatalf("%s: the earlier pull requests are %v, want %s#1, merged before run 1 was created, with run 2's deploy",
				read, pullRequestIDs(earlier), waitingRepo)
		}
		if got, want := shippedIDs(deploys.ShippedBy(window)), map[int64][]string{2: {waitingRepo + "#1"}}; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: the deploys ship %v, want %v", read, got, want)
		}
	}
	merged, window, err := ReadWindowRows(ctx, pool, settings, from, to, false, true)
	if err != nil {
		t.Fatalf("ReadWindowRows: %v", err)
	}
	if len(merged.PullRequests) != 0 {
		t.Fatalf("the window's pull requests are %v, want none", pullRequestIDs(merged.PullRequests))
	}
	shipsOne(t, "ReadWindowRows", window, merged.PullRequests)
	own, err := ReadDeploys(ctx, pool, settings, from, to)
	if err != nil {
		t.Fatalf("ReadDeploys: %v", err)
	}
	shipsOne(t, "ReadDeploys", own, nil)
	day, err := ReadDaysDeploys(ctx, pool, settings, []time.Time{from}, false)
	if err != nil {
		t.Fatalf("ReadDaysDeploys: %v", err)
	}
	if day.Refused[0] != nil {
		t.Fatalf("ReadDaysDeploys refused the day: %s", day.Refused[0])
	}
	shipsOne(t, "ReadDaysDeploys", day.Deploys[0], nil)
}

// If this test fails because it is brittle, delete it.
func TestEachDaysEarlierPullRequestsAreBoundedByTheirOwnWindow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	days := []time.Time{time.Date(2024, 5, 10, 0, 0, 0, 0, time.UTC), time.Date(2024, 5, 11, 0, 0, 0, 0, time.UTC)}
	settings := DeliverySettings{DeployRepo: waitingRepo, ProductionJobNames: []string{waitingJob}, ProductionApplyStepName: new(waitingStep)}
	var runs []waitingRun
	for i, day := range days {
		runs = append(runs, waitingRun{
			id: int64(i + 1), branch: "main", head: day.Add(30 * time.Minute), created: new(day.Add(time.Hour)),
			started: day.Add(time.Hour), done: day.Add(2 * time.Hour), result: DeliveryJobConclusionSuccess,
		})
	}
	seedWaitingHistory(t, ctx, pool, runs, []waitingPR{
		{waitingRepo, 1, days[0].Add(3 * time.Hour)},
		{waitingRepo, 2, days[0].Add(-50 * time.Hour)},
		{"acme/other", 1, days[0].Add(-time.Hour)},
	})
	attributeLinearHistory(t, ctx, pool, waitingRepo, settings.Production())
	attributeToRun(t, ctx, pool, waitingRepo, 2, 2)
	seedPullRequestsASecondApart(t, ctx, pool, waitingRepo, 1000, maxPullRequestsPerWindow, days[0].Add(-40*time.Hour))
	attributeSeededToRun(t, ctx, pool, waitingRepo, 1000, maxPullRequestsPerWindow, 1)
	firstWindow := fmt.Sprintf("[%s, %s)", time.Time{}.Format(time.RFC3339Nano), days[0].Format(time.RFC3339Nano))

	read, err := ReadDaysDeploys(ctx, pool, settings, days, true)
	if err != nil {
		t.Fatalf("ReadDaysDeploys with %d pull requests, the bound, shipped by the first day's deploy: %v", maxPullRequestsPerWindow, err)
	}
	first, second := read.Deploys[0].Earlier, read.Deploys[1].Earlier
	if len(first) != maxPullRequestsPerWindow || first[0].Number != 1001 || first[len(first)-1].Number != 1000+maxPullRequestsPerWindow {
		t.Fatalf("the first day's earlier pull requests number %d, want %s#1001 to #%d, every one its deploy shipped, oldest merge first", len(first), waitingRepo, 1000+maxPullRequestsPerWindow)
	}
	wantSecond := []string{waitingRepo + "#2", waitingRepo + "#1"}
	if got := pullRequestIDs(second); !slices.Equal(got, wantSecond) {
		t.Fatalf("the second day's earlier pull requests are %v, want %v: those its deploy shipped, whenever they merged, and none the first day's shipped", got, wantSecond)
	}
	shipped := func(day int) map[int64][]string {
		if _, err := read.Applies.Since(days[day]); err != nil {
			t.Fatalf("the apply runs of %s: %v", days[day].Format(time.DateOnly), err)
		}
		return shippedIDs(read.Deploys[day].ShippedBy(nil))
	}
	newest := fmt.Sprintf("%s#%d", waitingRepo, 1000+maxPullRequestsPerWindow)
	if got := shipped(0); len(got) != 1 || len(got[1]) != maxPullRequestsPerWindow || got[1][len(got[1])-1] != newest {
		t.Fatalf("the first day's deploy ships %d of its earlier pull requests, want run 1 to ship all %d, %s the last", len(got[1]), maxPullRequestsPerWindow, newest)
	}
	if got, want := shipped(1), map[int64][]string{2: wantSecond}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the second day's deploys ship %v, want %v", got, want)
	}

	seedPullRequestsASecondApart(t, ctx, pool, waitingRepo, 1000+maxPullRequestsPerWindow, 1, days[0].Add(-2*time.Second))
	attributeToRun(t, ctx, pool, waitingRepo, 1000+maxPullRequestsPerWindow+1, 1)
	read, err = ReadDaysDeploys(ctx, pool, settings, days, true)
	if err != nil {
		t.Fatalf("ReadDaysDeploys with %d pull requests shipped by the first day's deploy, past the bound of %d: %v, want the first day refused and the second answered",
			maxPullRequestsPerWindow+1, maxPullRequestsPerWindow, err)
	}
	refused := read.Refused[0]
	if refused == nil {
		t.Fatalf("ReadDaysDeploys answered %d earlier pull requests of the first day and refused none: its deploy shipped %d merged before it, past the bound of %d, and the share the second day leaves unused is not the first's",
			len(read.Deploys[0].Earlier), maxPullRequestsPerWindow+1, maxPullRequestsPerWindow)
	}
	if !refused.From.Equal(time.Time{}) || !refused.To.Equal(days[0]) || refused.Repo != waitingRepo || refused.Bound != maxPullRequestsPerWindow ||
		refused.Rows != RefusedEarlierPullRequests || !strings.Contains(refused.String(), firstWindow) ||
		!strings.Contains(refused.String(), strconv.Itoa(maxPullRequestsPerWindow)) || !strings.Contains(refused.String(), "shipped") {
		t.Fatalf("ReadDaysDeploys refused the first day as %q, want the pull requests of %s its deploys shipped, merged in %s, and the bound %d", refused, waitingRepo, firstWindow, maxPullRequestsPerWindow)
	}
	if !reflect.DeepEqual(read.Deploys[0], Deploys{}) {
		t.Fatalf("ReadDaysDeploys answered %d deploy runs and %d earlier pull requests of the refused first day, want none", len(read.Deploys[0].Started.Runs), len(read.Deploys[0].Earlier))
	}
	if _, err := read.Applies.Since(days[0]); err == nil {
		t.Fatal("the refused first day's apply runs can be taken, want them refused with the day")
	}
	if read.Refused[1] != nil {
		t.Fatalf("ReadDaysDeploys refused the second day too (%s), want it answered as before", read.Refused[1])
	}
	if got := pullRequestIDs(read.Deploys[1].Earlier); !slices.Equal(got, wantSecond) {
		t.Fatalf("beside the first day's refusal, the second day's earlier pull requests are %v, want %v", got, wantSecond)
	}
	if got, want := shipped(1), map[int64][]string{2: wantSecond}; !reflect.DeepEqual(got, want) {
		t.Fatalf("beside the first day's refusal, the second day's deploys ship %v, want %v", got, want)
	}
	t.Logf("past the bound: %s", refused)
}

func attributeToRun(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int, run int64) {
	t.Helper()
	tag, err := pool.Exec(ctx, `insert into pull_request_deploys (repo, number, merge_sha, deploy_id)
		select lower($1), $2, $3, id from deploys where source = 'delivery_run' and run_id = $4
		on conflict (repo, number) do update set deploy_id = excluded.deploy_id`, repo, number, fmt.Sprintf("%040x", number), run)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("attribute %s#%d to the deploy of run %d: %d rows, %v", repo, number, run, tag.RowsAffected(), err)
	}
}

func pullRequestIDs(prs []DeliveryPullRequest) []string {
	ids := make([]string, len(prs))
	for i, pr := range prs {
		ids[i] = pr.Repo + "#" + strconv.Itoa(pr.Number)
	}
	return ids
}

// seedPullRequestsASecondApart writes the first pull request with the triggers of its table on, and the others as copies
// of it. The triggers cost each row some milliseconds and write rows that no read of these tests asks for.
func seedPullRequestsASecondApart(t *testing.T, ctx context.Context, pool *store.Pool, repo string, first, count int, after time.Time) {
	t.Helper()
	if err := storetest.WithoutStatementTimeout(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `alter table delivery_pull_requests disable trigger delivery_pull_requests_changed`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at)
			select $1::text, $2::int + 1, 'feat: a widget', 'https://github.com/' || $1::text || '/pull/' || ($2::int + 1), 'octocat',
				merged - interval '1 hour', merged
			from (select $3::timestamptz + interval '1 second' as merged) moment
		`, repo, first, after); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			insert into delivery_pull_requests select copied.*
			from delivery_pull_requests stamped cross join generate_series(2, $3::int) n
			cross join lateral (select $4::timestamptz + n * interval '1 second' as merged) moment
			cross join lateral jsonb_populate_record(stamped, jsonb_build_object(
				'number', $2::int + n, 'url', 'https://github.com/' || $1::text || '/pull/' || ($2::int + n),
				'created_at', merged - interval '1 hour', 'merged_at', merged)) copied
			where stamped.repo = $1::text and stamped.number = $2::int + 1
		`, repo, first, count, after)
		return err
	}); err != nil {
		t.Fatalf("seed %d pull requests of %s: %v", count, repo, err)
	}
}

// attributeSeededToRun attributes the pull requests of seedPullRequestsASecondApart to the deploy of run. It writes both
// tables that the mirror trigger keeps alike, because the trigger costs each row some milliseconds.
func attributeSeededToRun(t *testing.T, ctx context.Context, pool *store.Pool, repo string, first, count int, run int64) {
	t.Helper()
	if err := storetest.WithoutStatementTimeout(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into pull_request_deploys (repo, number, merge_sha, deploy_id)
			select lower($1), $2::int + n, lpad(to_hex($2::int + n), 40, '0'), d.id
			from deploys d cross join generate_series(1, $3::int) n where d.source = 'delivery_run' and d.run_id = $4`, repo, first, count, run); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `update delivery_pull_requests p
			set deploy_id = a.deploy_id, deploy_merge_sha = a.merge_sha, deploy_attributed_at = a.attributed_at
			from pull_request_deploys a
			where a.repo = lower($1) and a.number > $2 and a.number <= $2 + $3 and lower(p.repo) = a.repo and p.number = a.number`, repo, first, count)
		if err == nil && tag.RowsAffected() != int64(count) {
			err = fmt.Errorf("%d rows", tag.RowsAffected())
		}
		return err
	}); err != nil {
		t.Fatalf("attribute %d pull requests of %s to the deploy of run %d: %v", count, repo, run, err)
	}
}

func seedWindowHistory(t *testing.T, ctx context.Context, pool *store.Pool, random *rand.Rand, base time.Time) {
	t.Helper()
	minutes := func(lo, hi int) time.Duration { return time.Duration(lo+random.IntN(hi-lo+1)) * time.Minute }
	success, failure := DeliveryJobConclusionSuccess, DeliveryJobConclusionFailure
	var runs []DeliveryRun
	var runJobs [][]DeliveryRunJob
	for i := range 30 + random.IntN(30) {
		id := int64(900 + i)
		created := base.Add(minutes(0, 14*24*60))
		started := created.Add(time.Duration(random.IntN(30)) * time.Second)
		run := DeliveryRun{
			Repo: waitingRepo, RunID: id, Kind: DeliveryRunKindDeploy, HeadSHA: fmt.Sprintf("%040d", id),
			HeadCommitAt: created.Add(-minutes(0, 60)), StartedAt: started, CreatedAt: &created,
			URL: fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", id), HeadBranch: new("main"), Event: new("push"),
		}
		switch random.IntN(10) {
		case 0:
			run.HeadBranch = new("feature/x")
		case 1:
			run.StartedAt = created.Add(minutes(14, 54))
		case 2:
			run.CreatedAt = nil
		}
		done := run.StartedAt.Add(minutes(5, 6*60) + time.Duration(i)*time.Millisecond)
		buildDone := run.StartedAt.Add(3 * time.Minute)
		jobs := []DeliveryRunJob{{Name: "build", StartedAt: &run.StartedAt, CompletedAt: &buildDone, Conclusion: &success}}
		production := DeliveryRunJob{Name: waitingJob, StartedAt: &run.StartedAt, CompletedAt: &done, ApplyStep: new(waitingStep)}
		switch draw := random.IntN(20); {
		case draw < 14:
			production.Conclusion, production.ApplyStepConclusion = &success, &success
		case draw < 17:
			production.Conclusion, production.ApplyStepConclusion = &failure, &failure
		case draw < 18:
			production.Conclusion, production.ApplyStepConclusion = new(DeliveryJobConclusionCancelled), new(DeliveryJobConclusionCancelled)
		default:
			production.Conclusion, production.ApplyStepConclusion = &success, new(DeliveryJobConclusionSkipped)
		}
		jobs = append(jobs, production)
		failed := *production.Conclusion == failure
		if random.IntN(10) < 3 {
			guardDone := done.Add(time.Minute)
			jobs = append(jobs, DeliveryRunJob{Name: []string{"test / unit", "deploy-verdict"}[random.IntN(2)], StartedAt: &run.StartedAt, CompletedAt: &guardDone, Conclusion: &failure})
			failed = true
		}
		conclusion := DeliveryRunConclusionSuccess
		if failed {
			conclusion = DeliveryRunConclusionFailure
		}
		run.Conclusion, run.CompletedAt = &conclusion, new(done.Add(2*time.Minute))
		for j := range jobs {
			jobs[j].Repo, jobs[j].RunID = waitingRepo, id
		}
		runs, runJobs = append(runs, run), append(runJobs, jobs)
	}
	var prs []waitingPR
	for i := range 30 + random.IntN(20) {
		repo := waitingRepo
		if random.IntN(8) == 0 {
			repo = "acme/other"
		}
		prs = append(prs, waitingPR{repo: repo, number: 600 + i, merged: base.Add(minutes(0, 14*24*60)).Truncate(time.Second)})
	}
	seedWaitingHistory(t, ctx, pool, nil, prs)
	for i, run := range runs {
		if err := UpsertRun(ctx, pool, run); err != nil {
			t.Fatalf("seed run %d: %v", run.RunID, err)
		}
		if err := UpsertRunJobs(ctx, pool, waitingRepo, run.RunID, nil, runJobs[i], ListedAfterEnd(nil)); err != nil {
			t.Fatalf("seed run %d's jobs: %v", run.RunID, err)
		}
	}
}

func shippedIDs(shipped map[int64][]*DeliveryPullRequest) map[int64][]string {
	ids := make(map[int64][]string, len(shipped))
	for runID, prs := range shipped {
		for _, pr := range prs {
			ids[runID] = append(ids[runID], pr.Repo+"#"+strconv.Itoa(pr.Number))
		}
	}
	return ids
}
