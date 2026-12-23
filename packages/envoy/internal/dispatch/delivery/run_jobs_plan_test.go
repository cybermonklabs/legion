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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// listEveryRunJobForRuns is every job of every run in runIDs on repo, keyed by run id, each run's
// in ListRunJobs' order (runJobsByRun): what a test reads back of the jobs it stored, whatever
// their names.
func listEveryRunJobForRuns(ctx context.Context, q store.Queryer, repo string, runIDs []int64) (map[int64][]DeliveryRunJob, error) {
	return runJobsByRun(ctx, q, runIDs, `select `+JobColumns+` from delivery_run_jobs where repo = $1 and run_id = any($2)`, repo, runIDs)
}

// The run jobs read names the jobs it reads in SQL, and the name is a key of the read and not a
// filter after it: `EXPLAIN (ANALYZE, BUFFERS)` of ListRunJobsForRuns' statement reads
// delivery_run_jobs through delivery_run_jobs_named (repo, name, run_id) alone, an index-only scan
// under an index condition that holds the repository, the names and the runs, which fetches no heap
// page once the table is vacuumed (requireTheNamedJobsReadIsIndexOnly), and answers only the named
// jobs of each run. Unfiltered, this read cost 660 ms a call at ten times the stated run rate
// (dispatch://INFRA-2916, R13), most of it the pull-request runs' dozens of jobs no caller of it
// reads.
func TestTheRunJobsReadKeysTheJobsItNames(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	started := time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC)
	success := DeliveryJobConclusionSuccess
	runs := []int64{820, 821, 822}
	held := []string{"build", "lint", "production / production-apply", "staging / staging-apply", "test / unit", "test / e2e"}
	for _, id := range runs {
		if err := UpsertRun(ctx, pool, changeTestRun(id, DeliveryRunKindDeploy, started, started)); err != nil {
			t.Fatalf("UpsertRun %d: %v", id, err)
		}
		jobs := make([]DeliveryRunJob, len(held))
		for i, name := range held {
			jobs[i] = DeliveryRunJob{Repo: "acme/widgets", RunID: id, Name: name, StartedAt: &started, CompletedAt: &started, Conclusion: &success}
		}
		if err := UpsertRunJobs(ctx, pool, "acme/widgets", id, nil, jobs, true); err != nil {
			t.Fatalf("UpsertRunJobs %d: %v", id, err)
		}
	}
	named := []string{"production / production-apply", "staging / staging-apply"}

	requireTheNamedJobsReadIsIndexOnly(t, ctx, pool, runs, named)

	byRun, err := ListRunJobsForRuns(ctx, pool, "acme/widgets", runs, named)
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
	if none, err := ListRunJobsForRuns(ctx, pool, "acme/widgets", runs, nil); err != nil || len(none) != 0 {
		t.Errorf("ListRunJobsForRuns with no name = %v, %v; want no job and no error", none, err)
	}
	every, err := listEveryRunJobForRuns(ctx, pool, "acme/widgets", runs)
	if err != nil {
		t.Fatalf("listEveryRunJobForRuns: %v", err)
	}
	if got := len(every[runs[0]]); got != len(held) {
		t.Errorf("listEveryRunJobForRuns' run %d holds %d jobs, want all %d", runs[0], got, len(held))
	}
}

// The timeline's reads of its deploy runs' jobs read the named jobs of each run through
// delivery_run_jobs_named (runJobsNamedForRunsQuery, requireTheNamedJobsReadIsIndexOnly) and each
// run's failed jobs through delivery_run_jobs_failing (runJobsFailedForRunsQuery), the partial index
// that holds the failed jobs alone, so they read in proportion to the runs' failures rather than
// every job they ran: `EXPLAIN (ANALYZE, BUFFERS)` of each statement reads delivery_run_jobs
// through its one index and through nothing else. Postgres plans no condition a partial index's
// predicate implies, so the failed read's index condition is the repository and the run. Each
// run's jobs the two answer (namedAndFailedJobs) are its named jobs and its failed ones, in
// ListRunJobs' order. FailedJobs, RootFailingJob, Production.Job and the deploys answer from them
// what they answer from every job the run holds.
func TestTheTimelinesRunJobsReadKeysTheNamedJobsAndTheFailedOnes(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	started := time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC)
	at := func(minutes int) *time.Time { v := started.Add(time.Duration(minutes) * time.Minute); return &v }
	success, failure, skipped := DeliveryJobConclusionSuccess, DeliveryJobConclusionFailure, DeliveryJobConclusionSkipped
	cancelled, timedOut := DeliveryJobConclusionCancelled, DeliveryJobConclusionTimedOut
	production := Production{JobNames: []string{"production / apply"}}
	held := map[int64][]DeliveryRunJob{
		// Two failed jobs, the guard finishing first, and the production job's caller skipped.
		840: {
			{Name: "build", StartedAt: at(0), CompletedAt: at(4), Conclusion: &success},
			{Name: "test / unit", StartedAt: at(4), CompletedAt: at(9), Conclusion: &failure},
			{Name: "lint", StartedAt: at(4), CompletedAt: at(6), Conclusion: &success},
			{Name: "deploy-verdict", StartedAt: at(4), CompletedAt: at(5), Conclusion: &failure},
			{Name: "production", Conclusion: &skipped},
			{Name: "notify-release", Conclusion: &skipped},
		},
		// The production job failed: a job both named and failed, answered once.
		841: {
			{Name: "build", StartedAt: at(0), CompletedAt: at(4), Conclusion: &success},
			{Name: "production / apply", StartedAt: at(10), CompletedAt: at(14), Conclusion: &failure},
			{Name: "notify-release", Conclusion: &skipped},
		},
		// A deploy whose only failed jobs are guards, so the root failing job is the first of them.
		842: {
			{Name: "build", StartedAt: at(0), CompletedAt: at(4), Conclusion: &success},
			{Name: "production / apply", StartedAt: at(10), CompletedAt: at(14), Conclusion: &success},
			{Name: "release-verdict", StartedAt: at(15), CompletedAt: at(18), Conclusion: &failure},
			{Name: "page-oncall", StartedAt: at(15), CompletedAt: at(20), Conclusion: &failure},
		},
		// A timed-out job failed; a cancelled production job did not.
		843: {
			{Name: "build", StartedAt: at(0), CompletedAt: at(4), Conclusion: &success},
			{Name: "test / e2e", StartedAt: at(4), CompletedAt: at(49), Conclusion: &timedOut},
			{Name: "production / apply", StartedAt: at(50), CompletedAt: at(52), Conclusion: &cancelled},
		},
	}
	runs := []int64{840, 841, 842, 843}
	listed := make([]DeliveryRun, len(runs))
	for i, id := range runs {
		listed[i] = changeTestRun(id, DeliveryRunKindDeploy, started, started)
		if err := UpsertRun(ctx, pool, listed[i]); err != nil {
			t.Fatalf("UpsertRun %d: %v", id, err)
		}
		for j := range held[id] {
			held[id][j].Repo, held[id][j].RunID = "acme/widgets", id
		}
		if err := UpsertRunJobs(ctx, pool, "acme/widgets", id, nil, held[id], true); err != nil {
			t.Fatalf("UpsertRunJobs %d: %v", id, err)
		}
	}
	names := production.JudgedJobNames()

	// The failed read is planned before the vacuum the named read's plan needs
	// (requireTheNamedJobsReadIsIndexOnly): once the one page of these sixteen jobs is all-visible,
	// Postgres 18.6 reads their failures by an index-only scan of delivery_run_jobs_named, which
	// holds every column the read answers, rather than through the partial index and the heap page.
	// The partial index's case rests on its holding a few in a hundred of a repository's jobs, which
	// a fixture of sixteen cannot show.
	failedPlan, failedRaw := explaintest.AnalyzedPlan(t, ctx, pool, runJobsFailedForRunsQuery, "acme/widgets", runs, names)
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

	namedJobs, err := ListRunJobsForRuns(ctx, pool, "acme/widgets", runs, names)
	if err != nil {
		t.Fatalf("ListRunJobsForRuns: %v", err)
	}
	failedJobs, err := listRunJobsFailedForRuns(ctx, pool, "acme/widgets", runs, names)
	if err != nil {
		t.Fatalf("listRunJobsFailedForRuns: %v", err)
	}
	byRun := namedAndFailedJobs(listed, namedJobs, failedJobs)
	every, err := listEveryRunJobForRuns(ctx, pool, "acme/widgets", runs)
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
		if got, want := FailedJobs(byRun[id]), FailedJobs(every[id]); !reflect.DeepEqual(got, want) {
			t.Errorf("run %d's FailedJobs of the read = %+v, of every job %+v", id, got, want)
		}
		if got, want := RootFailingJob(byRun[id]), RootFailingJob(every[id]); !reflect.DeepEqual(got, want) {
			t.Errorf("run %d's RootFailingJob of the read = %+v, of every job %+v", id, got, want)
		}
		if got, want := production.Job(byRun[id]), production.Job(every[id]); !reflect.DeepEqual(got, want) {
			t.Errorf("run %d's production job of the read = %+v, of every job %+v", id, got, want)
		}
	}
	if got, want := ProductionApplies(listed, byRun, production).Applies, ProductionApplies(listed, every, production).Applies; !reflect.DeepEqual(got, want) {
		t.Errorf("the deploys of the read = %+v, of every job %+v", got, want)
	}
	// The fixture tells the two apart: a root failing job past a guard, a guard as the root, a
	// deploy, and jobs that ended otherwise than in failure.
	if root := RootFailingJob(byRun[840]); root == nil || root.Name != "test / unit" {
		t.Errorf("run 840's root failing job = %+v, want test / unit, past the guard that failed first", root)
	}
	if root := RootFailingJob(byRun[842]); root == nil || root.Name != "release-verdict" {
		t.Errorf("run 842's root failing job = %+v, want release-verdict, the first of its guards to finish", root)
	}
	if root := RootFailingJob(byRun[843]); root == nil || root.Name != "test / e2e" {
		t.Errorf("run 843's root failing job = %+v, want test / e2e, which timed out", root)
	}
	if applies := ProductionApplies(listed, every, production).Applies; len(applies) != 1 || applies[0].RunID != 842 {
		t.Errorf("the deploys of every job = %+v, want run 842's alone", applies)
	}

	none, err := listRunJobsFailedForRuns(ctx, pool, "acme/widgets", runs, nil)
	if err != nil {
		t.Fatalf("listRunJobsFailedForRuns with no name: %v", err)
	}
	failures := 0
	for _, id := range runs {
		failures += len(FailedJobs(every[id]))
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

// requireTheNamedJobsReadIsIndexOnly vacuums delivery_run_jobs, as autovacuum keeps a table that is
// written, and holds the plan of runJobsNamedForRunsQuery over runs and names to one Index Only
// Scan of delivery_run_jobs_named, whose index condition holds the repository, the names and the
// runs, and which fetches no row from the heap: the vacuum marked every page of the table
// all-visible in the visibility map, which an index-only scan reads in place of the heap. One
// vacuum can leave a page unmarked while another test's transaction on the same server is still
// open (it then cannot judge the page's rows visible to every transaction), so the vacuum runs
// again until pg_class counts every page all-visible. Only the vacuum can change that count, so
// each poll vacuums, but a vacuum after the first visits only the pages still unmarked, and the
// table is analyzed, for the planner, once, after the wait.
//
// A vacuum marks a page all-visible only where each row's committed hint is set, and the hint of a
// row whose transaction committed asynchronously waits for that commit to be flushed, as the test
// servers' synchronous_commit off leaves the jobs' writes for a moment. A synchronous commit
// flushes the log past every commit before it, but only where its transaction wrote to the log:
// a temporary table's catalog rows are such a write, and the commit drops the table.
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
		if _, err := pool.Exec(ctx, `vacuum (freeze) delivery_run_jobs`); err != nil {
			t.Fatalf("vacuum delivery_run_jobs: %v", err)
		}
		var pages, visible int
		if err := pool.QueryRow(ctx, `select relpages, relallvisible from pg_class where oid = 'delivery_run_jobs'::regclass`).Scan(&pages, &visible); err != nil {
			t.Fatalf("read the visibility of delivery_run_jobs: %v", err)
		}
		return pages - visible, pages > 0 && pages == visible
	})
	if _, err := pool.Exec(ctx, `analyze delivery_run_jobs`); err != nil {
		t.Fatalf("analyze delivery_run_jobs: %v", err)
	}
	plan, raw := explaintest.AnalyzedPlan(t, ctx, pool, runJobsNamedForRunsQuery, "acme/widgets", runs, names)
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

// earlierFailedJobsForRunsQuery is the failure-only read the previous release sends. Keep its
// literal predicate independent of the current class-based read so the scale test exercises that
// release's unchanged SQL.
const earlierFailedJobsForRunsQuery = `select ` + JobColumns + ` from delivery_run_jobs where repo = $1 and run_id = any($2) and conclusion = 'failure' and name <> all($3)`

// TestTheRunJobsReadsUseTheirIndexesOnEveryPlanAtScale plans the run-jobs reads with nothing
// switched off, as the planner plans them for any reader, under each plan-cache mode (the plan made
// for the arguments' own values and the generic plan a cached statement settles on), over 20,000
// deploy runs with 100,000 jobs, about one in thirty of them failed, analyzed. No read scans
// delivery_run_jobs whole or reads another relation. The named read reads it through
// delivery_run_jobs_named (repo, name, run_id) or the primary key (repo, run_id, name), the two
// indexes whose three columns are each in its index condition, the job's name among them; the
// current and earlier failed reads use delivery_run_jobs_failing or the primary key, and no other
// index. The earlier read must still answer only literal failures after the old index is dropped,
// excluding another repository's same run id, another run and any name the caller excluded.
func TestTheRunJobsReadsUseTheirIndexesOnEveryPlanAtScale(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	// The triggers that log each change take a lock and write a row for each of the hundred
	// thousand rows, which this test's database, its own, does not need logged.
	for _, trigger := range []struct{ table, name string }{
		{"delivery_runs", "delivery_runs_changed"},
		{"delivery_run_jobs", "delivery_run_jobs_changed"},
	} {
		if _, err := pool.Exec(ctx, "alter table "+trigger.table+" disable trigger "+trigger.name); err != nil {
			t.Fatalf("stop logging %s's changes: %v", trigger.table, err)
		}
	}
	// One of the 20,000 runs belongs to another repository but shares a requested run id.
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
	// Each job's run is read from delivery_runs itself, so no job can break the foreign key to it,
	// which is checked once over the table as it is put back rather than once for each job.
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
	if _, err := pool.Exec(ctx, `analyze delivery_runs, delivery_run_jobs`); err != nil {
		t.Fatalf("analyze the seeded runs: %v", err)
	}
	runs := []int64{19997, 19998, 19999}
	for _, read := range []struct {
		name      string
		sql       string
		names     []string
		indexes   []string
		keys      []string // the index condition's keys, where the read's name must be among them
		wantNames []string // the earlier reader's exact failure-only answer for each requested run
	}{
		{"named", runJobsNamedForRunsQuery, []string{"production / production-apply", "notify-release"},
			[]string{"delivery_run_jobs_named", "delivery_run_jobs_pkey"}, []string{"repo =", "run_id = ANY", "name = ANY"}, nil},
		{"failed", runJobsFailedForRunsQuery, []string{"production / production-apply"},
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
					byRun, err := runJobsByRun(ctx, tx, runs, statement.SQL, statement.Args...)
					if err != nil {
						t.Fatalf("run the earlier reader under %s: %v", mode, err)
					}
					if len(byRun) != len(runs) {
						t.Errorf("the earlier reader answered %d runs, want exactly %v", len(byRun), runs)
					}
					for _, id := range runs {
						if got := jobNames(byRun[id]); !slices.Equal(got, read.wantNames) {
							t.Errorf("run %d's earlier-reader jobs = %q, want %q", id, got, read.wantNames)
						}
						for _, job := range byRun[id] {
							if job.Repo != "acme/widgets" || job.Conclusion == nil || *job.Conclusion != DeliveryJobConclusionFailure {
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

// checkForeignKeysOnceAfter drops table's foreign keys, runs write, and adds each back as it was
// (pg_get_constraintdef), which checks every row in one scan of the table, where the write made
// with them in place checks each row it writes on its own (a constraint trigger per row): the bulk
// load Postgres's documentation describes. table holds the same constraints, validated, once it
// returns. For a test's database of its own, which nothing else writes while write runs.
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

// The migration's actual predicate, the SQL read, and the Go consumer must select exactly the
// stored conclusions in the fail class, including timed_out and excluding a missing conclusion.
// The forced generic plan must use the new partial index, not merely a primary-key fallback.
func TestTheFailedJobsIndexAndReadHaveTheContractsMembershipOnAGenericPlan(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	const id int64 = 860
	started := time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC)
	if err := UpsertRun(ctx, pool, changeTestRun(id, DeliveryRunKindDeploy, started, started)); err != nil {
		t.Fatal(err)
	}
	jobs := []DeliveryRunJob{{Repo: repo, RunID: id, Name: "running"}}
	var want []string
	for _, conclusion := range DeliveryJobConclusions {
		name := string(conclusion)
		jobs = append(jobs, DeliveryRunJob{Repo: repo, RunID: id, Name: name, Conclusion: new(conclusion)})
		if cievidence.Conclusion(conclusion).Class() == cievidence.ClassFail {
			want = append(want, name)
		}
	}
	slices.Sort(want)
	if err := UpsertRunJobs(ctx, pool, repo, id, nil, jobs, false); err != nil {
		t.Fatal(err)
	}
	failed, err := listRunJobsFailedForRuns(ctx, pool, repo, []int64{id}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := jobNames(failed[id]); !slices.Equal(got, want) {
		t.Errorf("failed SQL membership = %q, want %q from the class table", got, want)
	}
	if got := jobNames(FailedJobs(jobs)); !slices.Equal(got, want) {
		t.Errorf("failed Go membership = %q, want %q from the class table", got, want)
	}
	excluded, err := listRunJobsFailedForRuns(ctx, pool, repo, []int64{id}, want)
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
	plan := explaintest.AnalyzedGenericPlan(t, ctx, tx, "failed_jobs_by_class", runJobsFailedForRunsQuery,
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

// Both SQL bodies that select a production job must agree with Production.Conclusion for every
// stored job and step conclusion, with and without the configured step's data.
func TestTheShippingSQLUsesTheConclusionTable(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo, jobName, step = "acme/widgets", "production / apply", "Apply"
	started := time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC)
	conclusions := []*DeliveryJobConclusion{nil}
	for _, conclusion := range DeliveryJobConclusions {
		conclusions = append(conclusions, new(conclusion))
	}
	var runs []DeliveryRun
	byRun := map[int64][]DeliveryRunJob{}
	for _, conclusion := range conclusions {
		for _, stepName := range []*string{nil, new(step), new("Another step")} {
			for _, stepConclusion := range conclusions {
				id := int64(900 + len(runs))
				run := changeTestRun(id, DeliveryRunKindDeploy, started, started)
				run.HeadBranch = new("main")
				job := DeliveryRunJob{Repo: repo, RunID: id, Name: jobName, StartedAt: &started, CompletedAt: &started,
					Conclusion: conclusion, ApplyStep: stepName, ApplyStepConclusion: stepConclusion}
				if err := UpsertRun(ctx, pool, run); err != nil {
					t.Fatal(err)
				}
				if err := UpsertRunJobs(ctx, pool, repo, id, nil, []DeliveryRunJob{job}, true); err != nil {
					t.Fatal(err)
				}
				runs = append(runs, run)
				byRun[id] = []DeliveryRunJob{job}
			}
		}
	}
	for _, configuredStep := range []*string{nil, new(step)} {
		production := Production{JobNames: []string{jobName}, ApplyStep: configuredStep}
		var want []int64
		for _, apply := range ProductionApplies(runs, byRun, production).Applies {
			want = append(want, apply.RunID)
		}
		slices.Sort(want)
		shipping, err := pool.Query(ctx, `select r.run_id `+shippingJobs("$1", "$2", "$3")+` order by r.run_id`,
			repo, production.JobNames, production.ApplyStep)
		if err != nil {
			t.Fatal(err)
		}
		shipped, err := pgx.CollectRows(shipping, pgx.RowTo[int64])
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(shipped, want) {
			t.Errorf("shippingJobs with configured step %v selected runs %v, want %v", configuredStep, shipped, want)
		}
		candidates, err := pool.Query(ctx, productionDeployCandidatesQuery, repo, production.JobNames, production.ApplyStep)
		if err != nil {
			t.Fatal(err)
		}
		recorded, err := pgx.CollectRows(candidates, func(row pgx.CollectableRow) (int64, error) {
			var id int64
			var head, url string
			var attempt *int
			var completed time.Time
			err := row.Scan(&id, &head, &attempt, &url, &completed)
			return id, err
		})
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(recorded)
		if !slices.Equal(recorded, want) {
			t.Errorf("RecordProductionDeploys' SQL with configured step %v selected runs %v, want %v", configuredStep, recorded, want)
		}
	}
}
