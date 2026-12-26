package delivery

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestTheRunJobsReadKeysTheJobsItNames(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	started := time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC)
	success := deliverydata.DeliveryJobConclusionSuccess
	runs := []int64{820, 821, 822}
	held := []string{"build", "lint", "production / production-apply", "staging / staging-apply", "test / unit", "test / e2e"}
	for _, id := range runs {
		if err := UpsertRun(ctx, pool, changeTestRun(id, deliverydata.DeliveryRunKindDeploy, started, started)); err != nil {
			t.Fatalf("UpsertRun %d: %v", id, err)
		}
		jobs := make([]deliverydata.DeliveryRunJob, len(held))
		for i, name := range held {
			jobs[i] = deliverydata.DeliveryRunJob{Repo: "acme/widgets", RunID: id, Name: name, StartedAt: &started, CompletedAt: &started, Conclusion: &success}
		}
		if err := UpsertRunJobs(ctx, pool, "acme/widgets", id, nil, jobs, ListedAfterEnd(nil)); err != nil {
			t.Fatalf("UpsertRunJobs %d: %v", id, err)
		}
	}
	named := []string{"production / production-apply", "staging / staging-apply"}

	requireTheNamedJobsReadIsIndexOnly(t, ctx, pool, runs, named)

	byRun, err := deliverystore.ListRunJobsForRuns(ctx, pool, "acme/widgets", runs, named)
	if err != nil {
		t.Fatalf("ListRunJobsForRuns: %v", err)
	}
	for _, id := range runs {
		var got []string
		for _, job := range byRun[id] {
			got = append(got, job.Name)
		}
		if !slices.Equal(got, named) {
			t.Errorf("run %d's jobs read by name = %v, want %v", id, got, named)
		}
	}
	if none, err := deliverystore.ListRunJobsForRuns(ctx, pool, "acme/widgets", runs, nil); err != nil || len(none) != 0 {
		t.Errorf("ListRunJobsForRuns with no name = %v, %v; want no job and no error", none, err)
	}
	every, err := deliverystore.ListEveryRunJobForRuns(ctx, pool, "acme/widgets", runs)
	if err != nil {
		t.Fatalf("listEveryRunJobForRuns: %v", err)
	}
	if got := len(every[runs[0]]); got != len(held) {
		t.Errorf("listEveryRunJobForRuns' run %d holds %d jobs, want all %d", runs[0], got, len(held))
	}
}

// If this test fails because it is brittle, delete it.
func TestTheTimelinesRunJobsReadKeysTheNamedJobsAndTheFailedOnes(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	started := time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC)
	at := func(minutes int) *time.Time { v := started.Add(time.Duration(minutes) * time.Minute); return &v }
	success, failure, skipped := deliverydata.DeliveryJobConclusionSuccess, deliverydata.DeliveryJobConclusionFailure, deliverydata.DeliveryJobConclusionSkipped
	cancelled, timedOut := deliverydata.DeliveryJobConclusionCancelled, deliverydata.DeliveryJobConclusionTimedOut
	production := deliverydata.Production{JobNames: []string{"production / apply"}}
	held := map[int64][]deliverydata.DeliveryRunJob{
		840: {
			{Name: "build", StartedAt: at(0), CompletedAt: at(4), Conclusion: &success},
			{Name: "test / unit", StartedAt: at(4), CompletedAt: at(9), Conclusion: &failure},
			{Name: "lint", StartedAt: at(4), CompletedAt: at(6), Conclusion: &success},
			{Name: "deploy-verdict", StartedAt: at(4), CompletedAt: at(5), Conclusion: &failure},
			{Name: "production", Conclusion: &skipped},
			{Name: "notify-release", Conclusion: &skipped},
		},
		841: {
			{Name: "build", StartedAt: at(0), CompletedAt: at(4), Conclusion: &success},
			{Name: "production / apply", StartedAt: at(10), CompletedAt: at(14), Conclusion: &failure},
			{Name: "notify-release", Conclusion: &skipped},
		},
		842: {
			{Name: "build", StartedAt: at(0), CompletedAt: at(4), Conclusion: &success},
			{Name: "production / apply", StartedAt: at(10), CompletedAt: at(14), Conclusion: &success},
			{Name: "release-verdict", StartedAt: at(15), CompletedAt: at(18), Conclusion: &failure},
			{Name: "page-oncall", StartedAt: at(15), CompletedAt: at(20), Conclusion: &failure},
		},
		843: {
			{Name: "build", StartedAt: at(0), CompletedAt: at(4), Conclusion: &success},
			{Name: "test / e2e", StartedAt: at(4), CompletedAt: at(49), Conclusion: &timedOut},
			{Name: "production / apply", StartedAt: at(50), CompletedAt: at(52), Conclusion: &cancelled},
		},
	}
	runs := []int64{840, 841, 842, 843}
	listed := make([]deliverydata.DeliveryRun, len(runs))
	for i, id := range runs {
		listed[i] = changeTestRun(id, deliverydata.DeliveryRunKindDeploy, started, started)
		if err := UpsertRun(ctx, pool, listed[i]); err != nil {
			t.Fatalf("UpsertRun %d: %v", id, err)
		}
		for j := range held[id] {
			held[id][j].Repo, held[id][j].RunID = "acme/widgets", id
		}
		if err := UpsertRunJobs(ctx, pool, "acme/widgets", id, nil, held[id], ListedAfterEnd(nil)); err != nil {
			t.Fatalf("UpsertRunJobs %d: %v", id, err)
		}
	}
	names := production.JudgedJobNames()

	failedPlan, failedRaw := explaintest.AnalyzedPlan(t, ctx, pool, deliverystore.RunJobsFailedForRuns.SQL(), "acme/widgets", runs, names)
	if scanned := scannedRelations(t, failedPlan); !slices.Equal(scanned, []string{"delivery_run_jobs"}) {
		t.Fatalf("the timeline's failed jobs read reads %v; want delivery_run_jobs alone:\n%s", scanned, failedRaw)
	}
	if explaintest.SeqScansRelation(t, failedPlan, "delivery_run_jobs") {
		t.Fatalf("the timeline's failed jobs read scans delivery_run_jobs whole:\n%s", failedRaw)
	}
	scan := indexScanOf(t, failedPlan, failedRaw, "delivery_run_jobs_failing")
	for _, key := range []string{"repo =", "run_id = ANY"} {
		if !strings.Contains(scan.Cond, key) {
			t.Fatalf("the failed read's index condition %q holds no %q; want the repository and the run to key delivery_run_jobs_failing:\n%s", scan.Cond, key, failedRaw)
		}
	}
	requireTheNamedJobsReadIsIndexOnly(t, ctx, pool, runs, names)

	namedJobs, err := deliverystore.ListRunJobsForRuns(ctx, pool, "acme/widgets", runs, names)
	if err != nil {
		t.Fatalf("ListRunJobsForRuns: %v", err)
	}
	failedJobs, err := deliverystore.ListRunJobsFailedForRuns(ctx, pool, "acme/widgets", runs, names)
	if err != nil {
		t.Fatalf("listRunJobsFailedForRuns: %v", err)
	}
	byRun := namedAndFailedJobs(listed, namedJobs, failedJobs)
	every, err := deliverystore.ListEveryRunJobForRuns(ctx, pool, "acme/widgets", runs)
	if err != nil {
		t.Fatalf("listEveryRunJobForRuns: %v", err)
	}
	for id, want := range map[int64][]string{
		840: {"deploy-verdict", "test / unit", "production"},
		841: {"production / apply"},
		842: {"production / apply", "page-oncall", "release-verdict"},
		843: {"test / e2e", "production / apply"},
	} {
		var got []string
		for _, job := range byRun[id] {
			got = append(got, job.Name)
		}
		if !slices.Equal(got, want) {
			t.Errorf("run %d's named and failed jobs = %q, want %q", id, got, want)
		}
		if got, want := deliverydata.FailedJobs(byRun[id]), deliverydata.FailedJobs(every[id]); !reflect.DeepEqual(got, want) {
			t.Errorf("run %d's FailedJobs of the read = %+v, of every job %+v", id, got, want)
		}
		if got, want := deliverydata.RootFailingJob(byRun[id]), deliverydata.RootFailingJob(every[id]); !reflect.DeepEqual(got, want) {
			t.Errorf("run %d's RootFailingJob of the read = %+v, of every job %+v", id, got, want)
		}
		if got, want := production.Job(byRun[id]), production.Job(every[id]); !reflect.DeepEqual(got, want) {
			t.Errorf("run %d's production job of the read = %+v, of every job %+v", id, got, want)
		}
	}
	if got, want := deliverydata.ProductionApplies(listed, byRun, production).Applies, deliverydata.ProductionApplies(listed, every, production).Applies; !reflect.DeepEqual(got, want) {
		t.Errorf("the deploys of the read = %+v, of every job %+v", got, want)
	}
	if root := deliverydata.RootFailingJob(byRun[840]); root == nil || root.Name != "test / unit" {
		t.Errorf("run 840's root failing job = %+v, want test / unit, past the guard that failed first", root)
	}
	if root := deliverydata.RootFailingJob(byRun[842]); root == nil || root.Name != "release-verdict" {
		t.Errorf("run 842's root failing job = %+v, want release-verdict, the first of its guards to finish", root)
	}
	if root := deliverydata.RootFailingJob(byRun[843]); root == nil || root.Name != "test / e2e" {
		t.Errorf("run 843's root failing job = %+v, want test / e2e, which timed out", root)
	}
	if applies := deliverydata.ProductionApplies(listed, every, production).Applies; len(applies) != 1 || applies[0].RunID != 842 {
		t.Errorf("the deploys of every job = %+v, want run 842's alone", applies)
	}

	none, err := deliverystore.ListRunJobsFailedForRuns(ctx, pool, "acme/widgets", runs, nil)
	if err != nil {
		t.Fatalf("listRunJobsFailedForRuns with no name: %v", err)
	}
	failures := 0
	for _, id := range runs {
		failures += len(deliverydata.FailedJobs(every[id]))
		for _, job := range none[id] {
			if job.Conclusion == nil || cievidence.Conclusion(*job.Conclusion).Class() != cievidence.ClassFail {
				t.Errorf("listRunJobsFailedForRuns with no name answers run %d's %s, which did not fail", id, job.Name)
			}
		}
	}
	answered := 0
	for _, jobs := range none {
		answered += len(jobs)
	}
	if answered != failures {
		t.Errorf("listRunJobsFailedForRuns with no name answers %d jobs, want the %d that failed", answered, failures)
	}
}

func requireTheNamedJobsReadIsIndexOnly(t *testing.T, ctx context.Context, pool *store.Pool, runs []int64, names []string) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the synchronous commit: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, statement := range []string{`set local synchronous_commit = on`, `create temporary table log_flush () on commit drop`} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit synchronously: %v", err)
	}
	testwait.Until(t, "every page of delivery_run_jobs all-visible", func() (int, bool) {
		if err := testdb.ExecSetupMaintenance(ctx, pool, `vacuum (freeze) delivery_run_jobs`); err != nil {
			t.Fatalf("vacuum delivery_run_jobs: %v", err)
		}
		var pages, visible int
		if err := pool.QueryRow(ctx, `select relpages, relallvisible from pg_class where oid = 'delivery_run_jobs'::regclass`).Scan(&pages, &visible); err != nil {
			t.Fatalf("read the visibility of delivery_run_jobs: %v", err)
		}
		return pages - visible, pages > 0 && pages == visible
	})
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze delivery_run_jobs`); err != nil {
		t.Fatalf("analyze delivery_run_jobs: %v", err)
	}
	plan, raw := explaintest.AnalyzedPlan(t, ctx, pool, deliverystore.RunJobsNamedForRuns.SQL(), "acme/widgets", runs, names)
	if read := scannedRelations(t, plan); !slices.Equal(read, []string{"delivery_run_jobs"}) {
		t.Fatalf("the run jobs read by name reads %v; want delivery_run_jobs alone:\n%s", read, raw)
	}
	scan := indexScanOf(t, plan, raw, "delivery_run_jobs_named")
	if scan.NodeType != "Index Only Scan" {
		t.Fatalf("the run jobs read by name reads delivery_run_jobs_named by an %s; want an Index Only Scan:\n%s", scan.NodeType, raw)
	}
	for _, key := range []string{"repo =", "name = ANY", "run_id = ANY"} {
		if !strings.Contains(scan.Cond, key) {
			t.Fatalf("the run jobs read's index condition %q holds no %q; want each of repo, name and run_id to key delivery_run_jobs_named:\n%s", scan.Cond, key, raw)
		}
	}
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Index == "delivery_run_jobs_named" && node.HeapFetches != 0 {
			t.Fatalf("the run jobs read by name fetched %g rows from the heap of the vacuumed table; want none:\n%s", node.HeapFetches, raw)
		}
	}
}

const earlierFailedJobsForRunsQuery = `select ` + deliverystore.JobColumns + ` from delivery_run_jobs where repo = $1 and run_id = any($2) and conclusion = 'failure' and name <> all($3)`

// If this test fails because it is brittle, delete it.
func TestTheRunJobsReadsUseTheirIndexesOnEveryPlanAtScale(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	for _, trigger := range []struct{ table, name string }{
		{"delivery_runs", "delivery_runs_changed"},
		{"delivery_run_jobs", "delivery_run_jobs_changed"},
	} {
		if _, err := pool.Exec(ctx, "alter table "+trigger.table+" disable trigger "+trigger.name); err != nil {
			t.Fatalf("stop logging %s's changes: %v", trigger.table, err)
		}
	}
	if _, err := pool.Exec(ctx, `
		with runs(repo, run_id) as (
			select 'acme/widgets', n from generate_series(1, 19999) n
			union all select 'acme/gadgets', 19998
		)
		insert into delivery_runs (repo, run_id, kind, head_sha, head_commit_at, started_at, created_at, url, head_branch, event)
		select repo, run_id, 'deploy', lpad(run_id::text, 40, '0'), at - interval '5 minutes', at, at,
			'https://github.com/' || repo || '/actions/runs/' || run_id, 'main', 'push'
		from runs, lateral (select now() - interval '365 days' + run_id * interval '25 minutes' as at) moment
	`); err != nil {
		t.Fatalf("seed the deploy runs: %v", err)
	}
	checkForeignKeysOnceAfter(t, ctx, pool, "delivery_run_jobs", func() {
		if _, err := pool.Exec(ctx, `
			insert into delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion)
			select r.repo, r.run_id, job.name, r.started_at, r.started_at + interval '10 minutes',
				case when r.run_id >= 19996 then
					case job.slot when 0 then 'failure' when 1 then 'timed_out'
						when 3 then 'failure' else 'success' end
					when (r.run_id * 7 + job.slot) % 66 = 0 then 'timed_out'
					when (r.run_id * 7 + job.slot) % 33 = 0 then 'failure' else 'success' end
			from delivery_runs r,
				(values (0, 'build'), (1, 'lint'), (2, 'test / unit'), (3, 'production / production-apply'), (4, 'notify-release')) job(slot, name)
		`); err != nil {
			t.Fatalf("seed the runs' jobs: %v", err)
		}
	})
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze delivery_runs, delivery_run_jobs`); err != nil {
		t.Fatalf("analyze the seeded runs: %v", err)
	}
	runs := []int64{19997, 19998, 19999}
	for _, read := range []struct {
		name      string
		sql       string
		names     []string
		indexes   []string
		keys      []string
		wantNames []string
	}{
		{"named", deliverystore.RunJobsNamedForRuns.SQL(), []string{"production / production-apply", "notify-release"},
			[]string{"delivery_run_jobs_named", "delivery_run_jobs_pkey"}, []string{"repo =", "run_id = ANY", "name = ANY"}, nil},
		{"failed", deliverystore.RunJobsFailedForRuns.SQL(), []string{"production / production-apply"},
			[]string{"delivery_run_jobs_failing", "delivery_run_jobs_pkey"}, nil, nil},
		{"earlier_failed", earlierFailedJobsForRunsQuery, []string{},
			[]string{"delivery_run_jobs_failing", "delivery_run_jobs_pkey"}, []string{"repo =", "run_id = ANY"},
			[]string{"build", "production / production-apply"}},
		{"earlier_failed_excluding_named", earlierFailedJobsForRunsQuery, []string{"production / production-apply"},
			[]string{"delivery_run_jobs_failing", "delivery_run_jobs_pkey"}, []string{"repo =", "run_id = ANY"}, []string{"build"}},
	} {
		statement := explaintest.Statement{SQL: read.sql, Args: []any{"acme/widgets", runs, read.names}}
		for _, mode := range explaintest.PlanCacheModes {
			t.Run(read.name+"/"+mode, func(t *testing.T) {
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				if _, err := tx.Exec(ctx, "set local plan_cache_mode = "+mode); err != nil {
					t.Fatalf("set plan_cache_mode = %s: %v", mode, err)
				}
				plan := json.RawMessage(explaintest.ExplainBuffered(t, ctx, tx, statement, mode, "json"))
				outline := explaintest.Outline(t, plan)
				if explaintest.SeqScansRelation(t, plan, "delivery_run_jobs") {
					t.Fatalf("under %s the %s read scans delivery_run_jobs whole:\n%s", mode, read.name, outline)
				}
				if scanned := scannedRelations(t, plan); !slices.Equal(scanned, []string{"delivery_run_jobs"}) {
					t.Fatalf("under %s the %s read reads %v, want delivery_run_jobs alone:\n%s", mode, read.name, scanned, outline)
				}
				scans := explaintest.IndexScans(t, plan)
				if len(scans) == 0 {
					t.Fatalf("under %s the %s read reads no index:\n%s", mode, read.name, outline)
				}
				for _, scan := range scans {
					if !slices.Contains(read.indexes, scan.Index) {
						t.Fatalf("under %s the %s read reads through %s, want one of %v:\n%s", mode, read.name, scan.Index, read.indexes, outline)
					}
					for _, key := range read.keys {
						if !strings.Contains(scan.Cond, key) {
							t.Fatalf("under %s the %s read's index condition %q holds no %q, which must key %s:\n%s", mode, read.name, scan.Cond, key, scan.Index, outline)
						}
					}
				}
				if read.wantNames != nil {
					rows, err := tx.Query(ctx, statement.SQL, statement.Args...)
					if err != nil {
						t.Fatalf("run the earlier reader under %s: %v", mode, err)
					}
					jobs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.DeliveryRunJob, error) {
						return deliverystore.ScanJob(row)
					})
					if err != nil {
						t.Fatalf("run the earlier reader under %s: %v", mode, err)
					}
					byRun := make(map[int64][]deliverydata.DeliveryRunJob, len(runs))
					for _, job := range jobs {
						byRun[job.RunID] = append(byRun[job.RunID], job)
					}
					if len(byRun) != len(runs) {
						t.Errorf("the earlier reader answered %d runs, want exactly %v", len(byRun), runs)
					}
					for _, id := range runs {
						if got := jobNames(byRun[id]); !slices.Equal(got, read.wantNames) {
							t.Errorf("run %d's earlier-reader jobs = %q, want %q", id, got, read.wantNames)
						}
						for _, job := range byRun[id] {
							if job.Repo != "acme/widgets" || job.Conclusion == nil || *job.Conclusion != deliverydata.DeliveryJobConclusionFailure {
								t.Errorf("the earlier reader answered %+v, want only acme/widgets' literal failure jobs", job)
							}
						}
					}
				}
				t.Logf("under %s the %s read reads %v", mode, read.name, scans)
			})
		}
	}
}

func checkForeignKeysOnceAfter(t *testing.T, ctx context.Context, pool *store.Pool, table string, write func()) {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select conname, pg_get_constraintdef(oid) from pg_constraint
		where conrelid = $1::regclass and contype = 'f' order by conname
	`, table)
	if err != nil {
		t.Fatalf("read %s's foreign keys: %v", table, err)
	}
	type foreignKey struct{ name, definition string }
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (foreignKey, error) {
		var key foreignKey
		err := row.Scan(&key.name, &key.definition)
		return key, err
	})
	if err != nil {
		t.Fatalf("read %s's foreign keys: %v", table, err)
	}
	for _, key := range keys {
		if _, err := pool.Exec(ctx, "alter table "+table+" drop constraint "+pgx.Identifier{key.name}.Sanitize()); err != nil {
			t.Fatalf("drop %s's foreign key %s: %v", table, key.name, err)
		}
	}
	write()
	for _, key := range keys {
		if _, err := pool.Exec(ctx, "alter table "+table+" add constraint "+pgx.Identifier{key.name}.Sanitize()+" "+key.definition); err != nil {
			t.Fatalf("add %s's foreign key %s back (%s): %v", table, key.name, key.definition, err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheFailedJobsIndexAndReadHaveTheContractsMembershipOnAGenericPlan(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	const id int64 = 860
	started := time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC)
	if err := UpsertRun(ctx, pool, changeTestRun(id, deliverydata.DeliveryRunKindDeploy, started, started)); err != nil {
		t.Fatal(err)
	}
	jobs := []deliverydata.DeliveryRunJob{{Repo: repo, RunID: id, Name: "running"}}
	var want []string
	for _, conclusion := range deliverydata.DeliveryJobConclusions {
		name := string(conclusion)
		jobs = append(jobs, deliverydata.DeliveryRunJob{Repo: repo, RunID: id, Name: name, Conclusion: new(conclusion)})
		if cievidence.Conclusion(conclusion).Class() == cievidence.ClassFail {
			want = append(want, name)
		}
	}
	slices.Sort(want)
	if err := UpsertRunJobs(ctx, pool, repo, id, nil, jobs, ListedWhileRunning()); err != nil {
		t.Fatal(err)
	}
	failed, err := deliverystore.ListRunJobsFailedForRuns(ctx, pool, repo, []int64{id}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := jobNames(failed[id]); !slices.Equal(got, want) {
		t.Errorf("failed SQL membership = %q, want %q from the class table", got, want)
	}
	if got := jobNames(deliverydata.FailedJobs(jobs)); !slices.Equal(got, want) {
		t.Errorf("failed Go membership = %q, want %q from the class table", got, want)
	}
	excluded, err := deliverystore.ListRunJobsFailedForRuns(ctx, pool, repo, []int64{id}, want)
	if err != nil || len(excluded[id]) != 0 {
		t.Errorf("the failed read with all failing jobs named = %v, %v; want no duplicate job", excluded, err)
	}
	var predicate string
	var valid bool
	if err := pool.QueryRow(ctx, `select pg_get_expr(indpred, indrelid), indisvalid from pg_index
		where indexrelid = 'delivery_run_jobs_failing'::regclass and indrelid = 'delivery_run_jobs'::regclass`).Scan(&predicate, &valid); err != nil {
		t.Fatalf("read the failing-jobs index predicate: %v", err)
	}
	if !valid {
		t.Fatal("delivery_run_jobs_failing is not valid")
	}
	rows, err := pool.Query(ctx, `select name from delivery_run_jobs where repo = $1 and run_id = $2 and (`+predicate+`) order by name`, repo, id)
	if err != nil {
		t.Fatalf("evaluate the index predicate on every stored conclusion: %v", err)
	}
	indexed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(indexed, want) {
		t.Errorf("index predicate membership = %q, want %q from the class table; predicate: %s", indexed, want, predicate)
	}
	var oldIndexAbsent bool
	if err := pool.QueryRow(ctx, `select to_regclass('delivery_run_jobs_failed') is null`).Scan(&oldIndexAbsent); err != nil {
		t.Fatalf("read the superseded failed-jobs index's absence: %v", err)
	}
	if !oldIndexAbsent {
		t.Fatal("delivery_run_jobs_failed is still installed after the index cutover")
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	plan := explaintest.AnalyzedGenericPlan(t, ctx, tx, "failed_jobs_by_class", deliverystore.RunJobsFailedForRuns.SQL(),
		[]string{"text", "bigint[]", "text[]"}, []string{store.QuoteLiteral(repo), "'{860}'::bigint[]", "'{}'::text[]"},
		"set local enable_seqscan = off", "set local enable_indexonlyscan = off")
	scan := indexScanOf(t, plan, string(plan), "delivery_run_jobs_failing")
	for _, key := range []string{"repo =", "run_id = ANY"} {
		if !strings.Contains(scan.Cond, key) {
			t.Errorf("the generic plan's index condition %q has no %q:\n%s", scan.Cond, key, plan)
		}
	}
	if nodes := explaintest.Nodes(t, plan); len(nodes) == 0 || nodes[0].Rows != float64(len(want)) {
		t.Errorf("the generic plan did not return the %d failing jobs:\n%s", len(want), plan)
	}
}

func TestTheShippingSQLUsesTheConclusionTable(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo, jobName, step = "acme/widgets", "production / apply", "Apply"
	started := time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC)
	conclusions := []*deliverydata.DeliveryJobConclusion{nil}
	for _, conclusion := range deliverydata.DeliveryJobConclusions {
		conclusions = append(conclusions, new(conclusion))
	}
	var runs []deliverydata.DeliveryRun
	byRun := map[int64][]deliverydata.DeliveryRunJob{}
	for _, conclusion := range conclusions {
		for _, stepName := range []*string{nil, new(step), new("Another step")} {
			for _, stepConclusion := range conclusions {
				id := int64(900 + len(runs))
				run := changeTestRun(id, deliverydata.DeliveryRunKindDeploy, started, started)
				run.HeadBranch = new("main")
				job := deliverydata.DeliveryRunJob{Repo: repo, RunID: id, Name: jobName, StartedAt: &started, CompletedAt: &started,
					Conclusion: conclusion, ApplyStep: stepName, ApplyStepConclusion: stepConclusion}
				if err := UpsertRun(ctx, pool, run); err != nil {
					t.Fatal(err)
				}
				if err := UpsertRunJobs(ctx, pool, repo, id, nil, []deliverydata.DeliveryRunJob{job}, ListedAfterEnd(nil)); err != nil {
					t.Fatal(err)
				}
				runs = append(runs, run)
				byRun[id] = []deliverydata.DeliveryRunJob{job}
			}
		}
	}
	for _, configuredStep := range []*string{nil, new(step)} {
		production := deliverydata.Production{JobNames: []string{jobName}, ApplyStep: configuredStep}
		var want []int64
		for _, apply := range deliverydata.ProductionApplies(runs, byRun, production).Applies {
			want = append(want, apply.RunID)
		}
		slices.Sort(want)
		shipped, err := deliverystore.ShippingRunIDs(ctx, pool, repo, production)
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(shipped)
		if !slices.Equal(shipped, want) {
			t.Errorf("shippingJobs with configured step %v selected runs %v, want %v", configuredStep, shipped, want)
		}
		candidates, err := deliverystore.ProductionDeployCandidates(ctx, pool, repo, production)
		if err != nil {
			t.Fatal(err)
		}
		recorded := make([]int64, len(candidates))
		for index, candidate := range candidates {
			if candidate.RunID == nil {
				t.Fatal("a production deployment candidate answered no run ID")
			}
			recorded[index] = *candidate.RunID
		}
		slices.Sort(recorded)
		if !slices.Equal(recorded, want) {
			t.Errorf("RecordProductionDeploys' SQL with configured step %v selected runs %v, want %v", configuredStep, recorded, want)
		}
	}
}
