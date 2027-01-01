package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func ListedWhileRunning() JobsListing { return JobsListing{} }

func TestJobsReadBeforeARunEndsLeaveItForTheBackfill(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	run := changeTestRun(800, DeliveryRunKindDeploy, started, started)
	if err := UpsertRun(ctx, pool, run); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	finished := started.Add(4 * time.Minute)
	listed := []FetchedRun{{RunID: 800, CompletedAt: &finished}}
	build := DeliveryRunJob{Repo: "acme/widgets", RunID: 800, Name: "build", StartedAt: &started}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 800, nil, []DeliveryRunJob{build}, ListedWhileRunning()); err != nil {
		t.Fatalf("UpsertRunJobs while running: %v", err)
	}
	jobs, err := ListRunJobs(ctx, pool, "acme/widgets", 800)
	if err != nil {
		t.Fatalf("ListRunJobs while running: %v", err)
	}
	if len(jobs) != 1 || jobs[0].CompletedAt != nil {
		t.Fatalf("jobs while running = %+v, want build without completed_at", jobs)
	}
	skip, err := ListRunIDsSkippingJobs(ctx, pool, "acme/widgets", listed)
	if err != nil {
		t.Fatalf("ListRunIDsSkippingJobs: %v", err)
	}
	if skip[800] {
		t.Fatal("a run whose jobs were read while it ran is skipped, want it listed")
	}
	success, runSuccess := DeliveryJobConclusionSuccess, DeliveryRunConclusionSuccess
	run.CompletedAt, run.Conclusion = &finished, &runSuccess
	if err := UpsertRun(ctx, pool, run); err != nil {
		t.Fatalf("UpsertRun once ended: %v", err)
	}
	build.CompletedAt, build.Conclusion = &finished, &success
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 800, nil, []DeliveryRunJob{build}, ListedAfterEnd(nil)); err != nil {
		t.Fatalf("UpsertRunJobs once ended: %v", err)
	}
	jobs, err = ListRunJobs(ctx, pool, "acme/widgets", 800)
	if err != nil {
		t.Fatalf("ListRunJobs once ended: %v", err)
	}
	if len(jobs) != 1 || jobs[0].CompletedAt == nil || !jobs[0].CompletedAt.Equal(finished) {
		t.Fatalf("jobs once ended = %+v, want build completed at %v", jobs, finished)
	}
	skip, err = ListRunIDsSkippingJobs(ctx, pool, "acme/widgets", listed)
	if err != nil {
		t.Fatalf("ListRunIDsSkippingJobs: %v", err)
	}
	if !skip[800] {
		t.Fatal("a run whose jobs were read after it ended is listed, want it skipped")
	}
}

// If this test fails because it is brittle, delete it.
func TestAListingAfterARunEndedThatHoldsARunningJobLeavesItForTheBackfill(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	ended, success := started.Add(10*time.Minute), DeliveryRunConclusionSuccess
	run := changeTestRun(802, DeliveryRunKindDeploy, started, started)
	run.CompletedAt, run.Conclusion = &ended, &success
	if err := UpsertRun(ctx, pool, run); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 802, nil, []DeliveryRunJob{
		{Repo: "acme/widgets", RunID: 802, Name: "widgets-release / widgets-release", StartedAt: &started},
	}, ListedAfterEnd(nil)); err != nil {
		t.Fatalf("UpsertRunJobs after the run ended, with a running job: %v", err)
	}
	jobs, err := ListRunJobs(ctx, pool, "acme/widgets", 802)
	if err != nil || len(jobs) != 1 || jobs[0].CompletedAt != nil {
		t.Fatalf("jobs after the listing = %+v, %v; want the one running job", jobs, err)
	}
	skip, err := ListRunIDsSkippingJobs(ctx, pool, "acme/widgets", []FetchedRun{{RunID: 802, CompletedAt: &ended}})
	if err != nil || skip[802] {
		t.Fatalf("backfill skips the run after a listing that holds a running job (%v), want it listed", err)
	}
}

func TestALateReadNeverUndoesAFinishedJob(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	finished := started.Add(20 * time.Minute)
	success, runSuccess := DeliveryJobConclusionSuccess, DeliveryRunConclusionSuccess
	run := changeTestRun(801, DeliveryRunKindDeploy, started, started)
	run.CompletedAt, run.Conclusion = &finished, &runSuccess
	if err := UpsertRun(ctx, pool, run); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	production := "widgets-release / widgets-release"
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 801, nil, []DeliveryRunJob{
		{Repo: "acme/widgets", RunID: 801, Name: "build", StartedAt: &started, CompletedAt: &finished, Conclusion: &success},
		{Repo: "acme/widgets", RunID: 801, Name: production, StartedAt: &started, CompletedAt: &finished, Conclusion: &success},
	}, ListedAfterEnd(nil)); err != nil {
		t.Fatalf("UpsertRunJobs finished: %v", err)
	}
	before := latestChange(t, ctx, pool)

	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 801, nil, []DeliveryRunJob{
		{Repo: "acme/widgets", RunID: 801, Name: production, StartedAt: &started},
	}, ListedWhileRunning()); err != nil {
		t.Fatalf("UpsertRunJobs late: %v", err)
	}
	jobs, err := ListRunJobs(ctx, pool, "acme/widgets", 801)
	if err != nil {
		t.Fatalf("ListRunJobs: %v", err)
	}
	for _, job := range jobs {
		if job.CompletedAt == nil || !job.CompletedAt.Equal(finished) || job.Conclusion == nil || *job.Conclusion != success {
			t.Fatalf("job %q after the late read = %+v, want it still finished with success at %v", job.Name, job, finished)
		}
	}
	var complete bool
	if err := pool.QueryRow(ctx, `select jobs_complete from delivery_runs where repo = 'acme/widgets' and run_id = 801`).Scan(&complete); err != nil {
		t.Fatalf("read jobs_complete: %v", err)
	}
	if !complete {
		t.Fatal("jobs_complete went back to false after a late read")
	}
	if changes := changesAfter(t, ctx, pool, before); len(changes) != 0 {
		t.Fatalf("a late read that changed nothing logged %+v", changes)
	}
}

func TestRunJobApplyStepRoundTripsAndResistsALateRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	if err := UpsertRun(ctx, pool, changeTestRun(806, DeliveryRunKindDeploy, started, started)); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	const step = "Run ./.github/actions/apply"
	skipped := DeliveryJobConclusionSkipped
	running := DeliveryRunJob{
		Repo: "acme/widgets", RunID: 806, Name: "production / production-apply", StartedAt: &started,
		ApplyStep: new(step), ApplyStepConclusion: &skipped,
	}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 806, nil, []DeliveryRunJob{running}, ListedWhileRunning()); err != nil {
		t.Fatalf("store running job: %v", err)
	}
	finished := started.Add(10 * time.Minute)
	success := DeliveryJobConclusionSuccess
	running.CompletedAt, running.Conclusion, running.ApplyStepConclusion = &finished, &success, &success
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 806, nil, []DeliveryRunJob{running}, ListedAfterEnd(nil)); err != nil {
		t.Fatalf("store finished job: %v", err)
	}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 806, nil, []DeliveryRunJob{{
		Repo: "acme/widgets", RunID: 806, Name: running.Name, StartedAt: &started, ApplyStep: new(step),
	}}, ListedWhileRunning()); err != nil {
		t.Fatalf("store stale running job: %v", err)
	}
	jobs, err := ListRunJobs(ctx, pool, "acme/widgets", 806)
	if err != nil {
		t.Fatalf("ListRunJobs: %v", err)
	}
	if len(jobs) != 1 || jobs[0].ApplyStep == nil || *jobs[0].ApplyStep != step ||
		jobs[0].ApplyStepConclusion == nil || *jobs[0].ApplyStepConclusion != DeliveryJobConclusionSuccess ||
		jobs[0].CompletedAt == nil || !jobs[0].CompletedAt.Equal(finished) {
		t.Fatalf("stored job = %+v, want the finished apply step result", jobs)
	}
}

func TestAListingThatRepeatsAJobNameStoresItAsWritingEachInTurn(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	if err := UpsertRun(ctx, pool, changeTestRun(804, DeliveryRunKindDeploy, started, started)); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	finished := started.Add(5 * time.Minute)
	success := DeliveryJobConclusionSuccess
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 804, nil, []DeliveryRunJob{
		{Repo: "acme/widgets", RunID: 804, Name: "test", StartedAt: &started, CompletedAt: &finished, Conclusion: &success},
		{Repo: "acme/widgets", RunID: 804, Name: "test", StartedAt: &started},
	}, ListedWhileRunning()); err != nil {
		t.Fatalf("UpsertRunJobs with a repeated name: %v", err)
	}
	jobs, err := ListRunJobs(ctx, pool, "acme/widgets", 804)
	if err != nil {
		t.Fatalf("ListRunJobs: %v", err)
	}
	if len(jobs) != 1 || jobs[0].CompletedAt == nil || !jobs[0].CompletedAt.Equal(finished) {
		t.Fatalf("jobs after a repeated name = %+v, want one test job completed at %v", jobs, finished)
	}
}

func TestAnEmptyListingStillWritesTheRunRow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	run := changeTestRun(805, DeliveryRunKindDeploy, started, started)
	if err := UpsertRun(ctx, pool, run); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	if err := MarkRunJobsUnfetchable(ctx, pool, "acme/widgets", 805, "not found"); err != nil {
		t.Fatalf("MarkRunJobsUnfetchable: %v", err)
	}
	runRow := func() (unfetchable bool, complete bool) {
		t.Helper()
		var at *time.Time
		if err := pool.QueryRow(ctx, `select jobs_unfetchable_at, jobs_complete from delivery_runs where repo = 'acme/widgets' and run_id = 805`).Scan(&at, &complete); err != nil {
			t.Fatalf("read the run: %v", err)
		}
		return at != nil, complete
	}
	if unfetchable, _ := runRow(); !unfetchable {
		t.Fatal("the run is not marked unfetchable before the listing")
	}

	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 805, nil, nil, ListedWhileRunning()); err != nil {
		t.Fatalf("UpsertRunJobs with an empty listing: %v", err)
	}
	if unfetchable, complete := runRow(); unfetchable || complete {
		t.Fatalf("run after an empty listing: unfetchable %v, jobs_complete %v; want false and false", unfetchable, complete)
	}
	ended, success := started.Add(10*time.Minute), DeliveryRunConclusionSuccess
	run.CompletedAt, run.Conclusion = &ended, &success
	if err := UpsertRun(ctx, pool, run); err != nil {
		t.Fatalf("UpsertRun once ended: %v", err)
	}
	if err := MarkRunJobsUnfetchable(ctx, pool, "acme/widgets", 805, "not found"); err != nil {
		t.Fatalf("MarkRunJobsUnfetchable once ended: %v", err)
	}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 805, nil, nil, ListedAfterEnd(nil)); err != nil {
		t.Fatalf("UpsertRunJobs with an empty listing after the run ended: %v", err)
	}
	if unfetchable, complete := runRow(); unfetchable || complete {
		t.Fatalf("run after an empty listing made after it ended: unfetchable %v, jobs_complete %v; want false and false", unfetchable, complete)
	}
	jobs, err := ListRunJobs(ctx, pool, "acme/widgets", 805)
	if err != nil || len(jobs) != 0 {
		t.Fatalf("jobs after empty listings = %+v, %v; want none", jobs, err)
	}
}

func TestAJobsWriteAndARunWriteOfOneRunNeverDeadlock(t *testing.T) {
	t.Parallel()
	pool, _ := deliveryTestPool(t)
	ctx := testwait.Context(t)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	run := changeTestRun(803, DeliveryRunKindDeploy, started, started)
	if err := UpsertRun(ctx, pool, run); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	finished := started.Add(10 * time.Minute)
	success := DeliveryJobConclusionSuccess
	jobs := []DeliveryRunJob{
		{Repo: "acme/widgets", RunID: 803, Name: "build", StartedAt: &started, CompletedAt: &finished, Conclusion: &success},
		{Repo: "acme/widgets", RunID: 803, Name: "widgets-release / widgets-release", StartedAt: &started, CompletedAt: &finished, Conclusion: &success},
	}
	runSuccess := DeliveryRunConclusionSuccess
	run.CompletedAt, run.Conclusion = &finished, &runSuccess

	gate, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the gate: %v", err)
	}
	defer func() { _ = gate.Rollback(ctx) }()
	if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(6900, 0)`); err != nil {
		t.Fatalf("take the change log's lock: %v", err)
	}
	jobsPool, jobsPID := oneConnectionPool(t, pool)
	jobsDone := make(chan error, 1)
	go func() { jobsDone <- UpsertRunJobs(ctx, jobsPool, "acme/widgets", 803, nil, jobs, ListedWhileRunning()) }()
	if err, early := storetest.WaitForQueuedBehind(t, gate, jobsPID, jobsDone); early {
		t.Fatalf("the jobs write answered (%v) before it queued behind the change log's lock this test holds", err)
	}
	runPool, runPID := oneConnectionPool(t, pool)
	runDone := make(chan error, 1)
	go func() { runDone <- UpsertRun(ctx, runPool, run) }()
	if err, early := storetest.WaitForQueuedBehind(t, gate, runPID, runDone); early {
		t.Fatalf("the run write answered (%v) before it queued behind the waiting jobs write", err)
	}
	if err := gate.Commit(ctx); err != nil {
		t.Fatalf("release the change log's lock: %v", err)
	}
	if err := testwait.Receive(t, "UpsertRunJobs to return once the gate committed", jobsDone); err != nil {
		t.Errorf("UpsertRunJobs: %v", err)
	}
	if err := testwait.Receive(t, "UpsertRun to return once the gate committed", runDone); err != nil {
		t.Errorf("UpsertRun: %v", err)
	}
	stored, err := ListRunJobs(ctx, pool, "acme/widgets", 803)
	if err != nil || len(stored) != 2 {
		t.Fatalf("jobs after both writes = %+v, %v; want both", stored, err)
	}
	var completed *time.Time
	var complete bool
	var finalAttempt *int
	if err := pool.QueryRow(ctx, `select completed_at, jobs_complete, jobs_final_attempt from delivery_runs where repo = 'acme/widgets' and run_id = 803`).Scan(&completed, &complete, &finalAttempt); err != nil {
		t.Fatalf("read the run: %v", err)
	}
	if completed == nil || !completed.Equal(finished) || !complete || finalAttempt != nil {
		t.Fatalf("run after both writes: completed_at %v, jobs_complete %v, jobs_final_attempt %v; want %v, true and null", completed, complete, finalAttempt, finished)
	}
}

func TestTwoJobsWritesOfOneRunListingItsJobsInOppositeOrdersNeverDeadlock(t *testing.T) {
	t.Parallel()
	shared, ctx := deliveryTestPool(t)
	pool := wideTestPool(t, shared)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	if err := UpsertRun(ctx, pool, changeTestRun(813, DeliveryRunKindDeploy, started, started)); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	names := []string{"build", "deploy", "e2e", "lint", "unit"}
	running := make([]DeliveryRunJob, len(names))
	for i, name := range names {
		running[i] = DeliveryRunJob{Repo: "acme/widgets", RunID: 813, Name: name, StartedAt: &started}
	}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 813, nil, running, ListedWhileRunning()); err != nil {
		t.Fatalf("UpsertRunJobs while running: %v", err)
	}
	finished, success := started.Add(10*time.Minute), DeliveryJobConclusionSuccess
	forward := make([]DeliveryRunJob, len(names))
	for i, name := range names {
		forward[i] = DeliveryRunJob{Repo: "acme/widgets", RunID: 813, Name: name, StartedAt: &started, CompletedAt: &finished, Conclusion: &success}
	}
	reversed := slices.Clone(forward)
	slices.Reverse(reversed)

	const pauseKey = int64(6900_0813)
	for _, statement := range []string{
		`create function delivery_test_pause_jobs() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock_shared(tg_argv[0]::bigint);
			return new;
		end $$`,
		fmt.Sprintf(`create trigger delivery_test_pause_jobs before update on delivery_run_jobs for each row
			when (new.repo = 'acme/widgets' and new.run_id = 813) execute function delivery_test_pause_jobs('%d')`, pauseKey),
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("pause the jobs' updates: %v", err)
		}
	}
	gate, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the gate: %v", err)
	}
	defer func() { _ = gate.Rollback(context.Background()) }()
	if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock($1)`, pauseKey); err != nil {
		t.Fatalf("take the pause's lock: %v", err)
	}

	firstWrite, secondWrite := storetest.NewRunningStatements(runJobsWrite), storetest.NewRunningStatements(runJobsWrite)
	firstPool, secondPool := storetest.Traced(t, pool, firstWrite, nil), storetest.Traced(t, pool, secondWrite, nil)
	first := goTimed(func() error {
		return UpsertRunJobs(ctx, firstPool, "acme/widgets", 813, nil, forward, ListedAfterEnd(nil))
	})
	firstPID, firstEarly, early := storetest.WaitForRunningQueuedBehind(t, gate, firstWrite, first)
	if early {
		t.Fatalf("the first jobs write answered (%v) before its first job's update queued behind the pause", firstEarly.err)
	}
	second := goTimed(func() error {
		return UpsertRunJobs(ctx, secondPool, "acme/widgets", 813, nil, reversed, ListedAfterEnd(nil))
	})
	secondPID, secondEarly, early := storetest.WaitForRunningQueuedBehind(t, gate, secondWrite, second)
	if early {
		t.Fatalf("the jobs write in the opposite order answered (%v) before it queued behind the first write", secondEarly.err)
	}
	storetest.WaitForEachQueuedBehind(t, gate, firstPID, secondPID)
	if err := gate.Commit(ctx); err != nil {
		t.Fatalf("let the writes on: %v", err)
	}
	requireNotDeadlocked(t, "the first jobs write", testwait.Receive(t, "the first write to finish", first).err)
	requireNotDeadlocked(t, "the jobs write in the opposite order", testwait.Receive(t, "the second write to finish", second).err)
	stored, err := ListRunJobs(ctx, pool, "acme/widgets", 813)
	if err != nil || len(stored) != len(names) {
		t.Fatalf("jobs after both writes = %d, %v; want %d", len(stored), err, len(names))
	}
	for _, job := range stored {
		if job.CompletedAt == nil || !job.CompletedAt.Equal(finished) {
			t.Errorf("job %s completed at %v after both writes; want %v", job.Name, job.CompletedAt, finished)
		}
	}
}

func jobsForLockTest(t *testing.T, pool *store.Pool, runID int64) []DeliveryRunJob {
	t.Helper()
	ctx := t.Context()
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	run := changeTestRun(runID, DeliveryRunKindDeploy, started, started)
	if err := UpsertRun(ctx, pool, run); err != nil {
		t.Fatal(err)
	}
	jobs := []DeliveryRunJob{
		{Repo: run.Repo, RunID: runID, Name: "build", StartedAt: &started},
		{Repo: run.Repo, RunID: runID, Name: "test", StartedAt: &started},
	}
	if err := UpsertRunJobs(ctx, pool, run.Repo, runID, nil, jobs, ListedWhileRunning()); err != nil {
		t.Fatal(err)
	}
	for i := range jobs {
		jobs[i].CompletedAt = new(started.Add(time.Minute))
		jobs[i].Conclusion = new(DeliveryJobConclusionSuccess)
	}
	return jobs
}

// If this test fails because it is brittle, delete it.
func TestAJobsWriteOfThePreviousReleaseAndOneOfThisBuildNeverDeadlock(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo, runID = "acme/widgets", 814
	jobs := jobsForLockTest(t, pool, runID)
	previous, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer previous.Rollback(ctx)
	if _, err := previous.Exec(ctx, `
		update delivery_runs
		set jobs_unfetchable_at = null, jobs_unfetchable_reason = null, jobs_complete = delivery_runs.jobs_complete or $3
		where repo = $1 and run_id = $2`, repo, runID, true); err != nil {
		t.Fatal(err)
	}
	headWrite := storetest.NewRunningStatements(runJobsWrite)
	headPool := storetest.Traced(t, pool, headWrite, nil)
	head := goTimed(func() error { return UpsertRunJobs(ctx, headPool, repo, runID, nil, jobs, ListedAfterEnd(nil)) })
	if _, answer, early := storetest.WaitForRunningQueuedBehind(t, previous, headWrite, head); early {
		t.Fatalf("this build's jobs write answered (%v) before it queued behind the previous release's run row", answer.err)
	}

	_, err = previous.Exec(ctx, `
		insert into delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion, apply_step, apply_step_conclusion)
		select $1, $2, name, $4, $5, 'success', null, null from unnest($3::text[]) as job(name)
		on conflict (repo, run_id, name) do update set
			started_at = excluded.started_at, completed_at = excluded.completed_at, conclusion = excluded.conclusion,
			apply_step = excluded.apply_step, apply_step_conclusion = excluded.apply_step_conclusion
		where delivery_run_jobs.completed_at is null or excluded.completed_at is not null`,
		repo, runID, []string{"build", "test"}, jobs[0].StartedAt, jobs[0].CompletedAt)
	requireNotDeadlocked(t, "the previous release's jobs write", err)
	if err == nil {
		requireNotDeadlocked(t, "the previous release's commit", previous.Commit(ctx))
	} else {
		_ = previous.Rollback(ctx)
	}
	requireNotDeadlocked(t, "this build's jobs write", testwait.Receive(t, "this build's jobs write to finish", head).err)
}

func TestAJobsWriteTakesItsJobRowsInNameOrder(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo, runID = "acme/widgets", 815
	jobs := jobsForLockTest(t, pool, runID)
	reader, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Rollback(ctx)
	const lockJob = `select 1 from delivery_run_jobs where repo = $1 and run_id = $2 and name = $3 for no key update`
	if err := reader.QueryRow(ctx, lockJob, repo, runID, "build").Scan(new(int)); err != nil {
		t.Fatal(err)
	}
	slices.Reverse(jobs)
	headWrite := storetest.NewRunningStatements(runJobsWrite)
	headPool := storetest.Traced(t, pool, headWrite, nil)
	head := goTimed(func() error { return UpsertRunJobs(ctx, headPool, repo, runID, nil, jobs, ListedAfterEnd(nil)) })
	if _, answer, early := storetest.WaitForRunningQueuedBehind(t, reader, headWrite, head); early {
		t.Fatalf("the jobs write answered (%v) before it queued behind the reader's lock of the build job", answer.err)
	}

	err = reader.QueryRow(ctx, lockJob, repo, runID, "test").Scan(new(int))
	requireNotDeadlocked(t, "the reader locking the next job", err)
	_ = reader.Rollback(ctx)
	requireNotDeadlocked(t, "the jobs write", testwait.Receive(t, "the jobs write to finish", head).err)
}

// If this test fails because it is brittle, delete it.
func TestAJobsWriteOfARunThatIsNotStoredAnswersAnError(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo, runID = "acme/widgets", 817
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	finished, success := started.Add(time.Minute), DeliveryJobConclusionSuccess
	jobs := []DeliveryRunJob{
		{Repo: repo, RunID: runID, Name: "build", StartedAt: &started, CompletedAt: &finished, Conclusion: &success},
		{Repo: repo, RunID: runID, Name: "test", StartedAt: &started, CompletedAt: &finished, Conclusion: &success},
	}
	err := UpsertRunJobs(ctx, pool, repo, runID, nil, jobs, ListedAfterEnd(nil))
	if !errors.Is(err, ErrRunGone) {
		t.Errorf("the jobs write of a run that is not stored answered %v; want ErrRunGone", err)
	} else if message := err.Error(); !strings.Contains(message, repo) || !strings.Contains(message, fmt.Sprint(runID)) {
		t.Errorf("the jobs write's error %q does not name both the run %d and the repository %s", message, runID, repo)
	}
	if stored, err := ListRunJobs(ctx, pool, repo, runID); err != nil || len(stored) != 0 {
		t.Errorf("jobs of run %d under %s after the write = %+v, %v; want none", runID, repo, stored, err)
	}
}

func TestReconcilePrunesChangesOlderThanADay(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	if _, err := pool.Exec(ctx, `delete from delivery_changes`); err != nil {
		t.Fatalf("clear the change log: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into delivery_changes (at, kind) values (now() - interval '25 hours', 'settings'), (now() - interval '1 hour', 'settings')
	`); err != nil {
		t.Fatalf("seed changes: %v", err)
	}

	fake := newFakeGitHub(t)
	for _, workflow := range []string{"deploy.yml", "pr-checks.yml"} {
		fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2F"+workflow+"/runs", func(w http.ResponseWriter, r *http.Request) {
			mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
		})
	}
	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)

	settings, err := GetSettings(ctx, pool)
	if err != nil || settings.LastError != nil {
		t.Fatalf("the pass failed: %v, last_error %v", err, settings.LastError)
	}
	var old, recent int
	if err := pool.QueryRow(ctx, `
		select count(*) filter (where at < now() - interval '24 hours'), count(*) filter (where at >= now() - interval '24 hours')
		from delivery_changes where kind = 'settings'
	`).Scan(&old, &recent); err != nil {
		t.Fatalf("count changes: %v", err)
	}
	if old != 0 || recent != 1 {
		t.Fatalf("after a pass: %d changes older than a day and %d newer, want 0 and 1", old, recent)
	}
}
