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

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestJobsReadBeforeARunEndsLeaveItForTheBackfill: jobs read while the run was still running leave
// the run on the backfill's list, so the rest of its jobs are read; jobs read after it ended take
// it off.
func TestJobsReadBeforeARunEndsLeaveItForTheBackfill(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	run := changeTestRun(800, DeliveryRunKindDeploy, started, started)
	if err := UpsertRun(ctx, pool, run); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	finished := started.Add(4 * time.Minute)
	// The run as a pass's listing holds it once it has ended.
	listed := []FetchedRun{{RunID: 800, CompletedAt: &finished}}
	build := DeliveryRunJob{Repo: "acme/widgets", RunID: 800, Name: "build", StartedAt: &started}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 800, []DeliveryRunJob{build}, ListedWhileRunning()); err != nil {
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
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 800, []DeliveryRunJob{build}, ListedAfterEnd(nil)); err != nil {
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

// TestAListingAfterARunEndedThatHoldsARunningJobLeavesItForTheBackfill: a listing made after the
// run ended marks the run's jobs complete only when every job of it has finished, so one that
// still holds a job without its completion stores that job and leaves the run on the backfill's
// list.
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
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 802, []DeliveryRunJob{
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

// TestALateReadNeverUndoesAFinishedJob: a read taken while the run ran, landing after one taken
// once it ended, keeps every finished job and the run's completeness, and logs no change.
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
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 801, []DeliveryRunJob{
		{Repo: "acme/widgets", RunID: 801, Name: "build", StartedAt: &started, CompletedAt: &finished, Conclusion: &success},
		{Repo: "acme/widgets", RunID: 801, Name: production, StartedAt: &started, CompletedAt: &finished, Conclusion: &success},
	}, ListedAfterEnd(nil)); err != nil {
		t.Fatalf("UpsertRunJobs finished: %v", err)
	}
	before := latestChange(t, ctx, pool)

	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 801, []DeliveryRunJob{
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

// TestRunJobApplyStepRoundTripsAndResistsALateRead proves step data follows the job's existing
// monotonic upsert rule: a later finished listing replaces a running listing, while a stale
// running listing cannot erase the finished result.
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
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 806, []DeliveryRunJob{running}, ListedWhileRunning()); err != nil {
		t.Fatalf("store running job: %v", err)
	}
	finished := started.Add(10 * time.Minute)
	success := DeliveryJobConclusionSuccess
	running.CompletedAt, running.Conclusion, running.ApplyStepConclusion = &finished, &success, &success
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 806, []DeliveryRunJob{running}, ListedAfterEnd(nil)); err != nil {
		t.Fatalf("store finished job: %v", err)
	}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 806, []DeliveryRunJob{{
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

// TestAListingThatRepeatsAJobNameStoresItAsWritingEachInTurn: two jobs of one run may share a name,
// and the one statement that writes a run's jobs folds them by the rule a write follows, so a
// finished one wins over an unfinished one whichever GitHub listed first.
func TestAListingThatRepeatsAJobNameStoresItAsWritingEachInTurn(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	if err := UpsertRun(ctx, pool, changeTestRun(804, DeliveryRunKindDeploy, started, started)); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	finished := started.Add(5 * time.Minute)
	success := DeliveryJobConclusionSuccess
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 804, []DeliveryRunJob{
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

// TestAnEmptyListingStillWritesTheRunRow: GitHub may list no jobs for a run that has not created
// them yet. Such a listing writes no job, but it is still a successful listing: it clears the run's
// jobs-unfetchable mark, made while the run ran or after it ended. It marks the run's jobs complete
// in neither case, since it proves nothing of the jobs GitHub has still to create.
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

	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 805, nil, ListedWhileRunning()); err != nil {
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
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 805, nil, ListedAfterEnd(nil)); err != nil {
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

// TestAJobsWriteAndARunWriteOfOneRunNeverDeadlock: a run's jobs and the run's own completion are
// written by separate consumers (JobIntake and Intake) and race for the same run. A single-statement
// run write takes the run row's lock and then, in delivery_runs' change trigger, the change log's
// advisory lock (0100); the jobs write must take the two in that order too. Here the change log's
// lock is held while the jobs write starts and waits for it, then the run write starts and waits
// behind it, and then the lock is let go: in the opposite order the jobs write would hold the
// change log's lock while it waits for the row the run write holds, and Postgres refuses one of
// them as a deadlock (40P01). Each write runs on a connection of its own, and each wait watches
// that write's backend (storetest.WaitForQueuedBehind), so no other backend queued behind the gate
// ends either wait, a write that answers before it queued fails at once, and the run write starts
// only once the jobs write has queued. The job intake listed the jobs while the run ran, so its
// write leaves the run's jobs incomplete for the reconcile to read again.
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
	go func() { jobsDone <- UpsertRunJobs(ctx, jobsPool, "acme/widgets", 803, jobs, ListedWhileRunning()) }()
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
	if err := pool.QueryRow(ctx, `select completed_at, jobs_complete from delivery_runs where repo = 'acme/widgets' and run_id = 803`).Scan(&completed, &complete); err != nil {
		t.Fatalf("read the run: %v", err)
	}
	if completed == nil || !completed.Equal(finished) || complete {
		t.Fatalf("run after both writes: completed_at %v, jobs_complete %v; want %v and false", completed, complete, finished)
	}
}

// TestTwoJobsWritesOfOneRunListingItsJobsInOppositeOrdersNeverDeadlock pauses the first write
// during its first job's update. The other write lists the jobs in reverse order but waits
// behind the first on the run row. Both writes must finish once the first can continue.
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
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 813, running, ListedWhileRunning()); err != nil {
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

	first := goTimed(func() error { return UpsertRunJobs(ctx, pool, "acme/widgets", 813, forward, ListedAfterEnd(nil)) })
	// The first jobs write reaches its first job's update.
	storetest.WaitForLockWaiters(t, gate, 1)
	second := goTimed(func() error { return UpsertRunJobs(ctx, pool, "acme/widgets", 813, reversed, ListedAfterEnd(nil)) })
	// The second jobs write queues behind the first write.
	storetest.WaitForLockWaiters(t, gate, 2)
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

// jobsForLockTest seeds two unfinished jobs so both writers have existing rows to lock.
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
	if err := UpsertRunJobs(ctx, pool, run.Repo, runID, jobs, ListedWhileRunning()); err != nil {
		t.Fatal(err)
	}
	for i := range jobs {
		jobs[i].CompletedAt = new(started.Add(time.Minute))
		jobs[i].Conclusion = new(DeliveryJobConclusionSuccess)
	}
	return jobs
}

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
	// The previous release updates the run before sending its jobs upsert. No mark needs
	// clearing, so the update holds the run row but does not log a change.
	if _, err := previous.Exec(ctx, `
		update delivery_runs
		set jobs_unfetchable_at = null, jobs_unfetchable_reason = null, jobs_complete = delivery_runs.jobs_complete or $3
		where repo = $1 and run_id = $2`, repo, runID, true); err != nil {
		t.Fatal(err)
	}
	head := goTimed(func() error { return UpsertRunJobs(ctx, pool, repo, runID, jobs, ListedAfterEnd(nil)) })
	storetest.WaitForLockWaiters(t, previous, 1)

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
	head := goTimed(func() error { return UpsertRunJobs(ctx, pool, repo, runID, jobs, ListedAfterEnd(nil)) })
	storetest.WaitForLockWaiters(t, reader, 1)

	err = reader.QueryRow(ctx, lockJob, repo, runID, "test").Scan(new(int))
	requireNotDeadlocked(t, "the reader locking the next job", err)
	_ = reader.Rollback(ctx)
	requireNotDeadlocked(t, "the jobs write", testwait.Receive(t, "the jobs write to finish", head).err)
}

func TestTheRenamePassAndARunsJobsWriteNeverDeadlock(t *testing.T) {
	t.Parallel()
	shared, ctx := deliveryTestPool(t)
	pool := wideTestPool(t, shared)
	const repo, renamed, runID = "acme/widgets", "acme/renamed", 816
	jobs := jobsForLockTest(t, pool, runID)
	// Pause the jobs write after it locks a job. Without prelocking the runs line can
	// copy the run and take the change log's lock while the jobs write is paused.
	for _, sql := range []string{
		`create function pause_rename_test_job() returns trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock(816); return new; end $$`,
		`create trigger pause_rename_test_job before update on delivery_run_jobs for each row
		when (new.repo = 'acme/widgets' and old.repo = new.repo)
		execute function pause_rename_test_job()`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	gate, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(ctx)
	if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(816)`); err != nil {
		t.Fatal(err)
	}
	write := goTimed(func() error { return UpsertRunJobs(ctx, pool, repo, runID, jobs, ListedAfterEnd(nil)) })
	storetest.WaitForLockWaiters(t, gate, 1)
	pass := goTimed(func() error {
		return store.RewriteRenamedRepositories(ctx, pool, []store.RepoRename{{From: repo, To: renamed}}).Err()
	})
	// The pass is now waiting on a row the paused jobs write holds, not just running beside it.
	storetest.WaitForLockWaiters(t, gate, 2)
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireNotDeadlocked(t, "the old-name jobs write", testwait.Receive(t, "the old-name jobs write to finish", write).err)
	requireNotDeadlocked(t, "the rename pass", testwait.Receive(t, "the rename pass to finish", pass).err)
	if !t.Failed() {
		stored, err := ListRunJobs(ctx, pool, renamed, runID)
		if err != nil || len(stored) != 2 || stored[0].CompletedAt == nil || stored[1].CompletedAt == nil {
			t.Fatalf("jobs under the new name = %+v, %v; want both completed jobs", stored, err)
		}
	}
}

// TestTheRenamePassAndARunWriteUnderTheNewNameNeverDeadlock: the rename pass copies a run under
// the repository's new name while a webhook write (UpsertRun) stores that run under the new name,
// in each order. A trigger holds whichever of the two inserts the new name's row first, once it
// holds that row and before that row's change trigger runs, and the other then starts and waits on
// that row, so the two overlap. Before it meets the run, the pass moves a run of an earlier pair
// and deletes a run whose twin the new name holds, writes whose triggers take the change log's
// lock. The pass must still wait for the row before it takes that lock: else the write, let on,
// waits for the lock while the pass waits for the write's row, and Postgres refuses one of them as
// a deadlock (40P01). Both end with no error, and the run is stored once, under the new name, as
// the write wrote it: a run the write stored first is a collision, whose row under the old name
// the pass deletes.
func TestTheRenamePassAndARunWriteUnderTheNewNameNeverDeadlock(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name      string
		passFirst bool
	}{
		{name: "the pass first", passFirst: true},
		{name: "the run write first", passFirst: false},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			shared, ctx := deliveryTestPool(t)
			pool := wideTestPool(t, shared)
			const earlier, earlierRenamed = "acme/gizmos", "acme/gadgets"
			const repo, renamed = "acme/widgets", "acme/renamed"
			const runID, twinnedID, earlierID = 818, 819, 820
			started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
			deployRun := func(repo string, id int64, sha string) DeliveryRun {
				run := changeTestRun(id, DeliveryRunKindDeploy, started, started)
				run.Repo, run.HeadSHA = repo, sha
				run.URL = fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, id)
				return run
			}
			for _, stored := range []DeliveryRun{
				deployRun(repo, runID, "old"),
				deployRun(repo, twinnedID, "old"),
				deployRun(renamed, twinnedID, "twin"),
				deployRun(earlier, earlierID, "earlier"),
			} {
				if err := UpsertRun(ctx, pool, stored); err != nil {
					t.Fatalf("UpsertRun: %v", err)
				}
			}
			// Postgres fires the triggers of one event in the order of their names, and this name
			// sorts before delivery_runs_changed, so the writer it holds has the new name's row and
			// has not yet logged it.
			for _, sql := range []string{
				`create function hold_new_name_run() returns trigger language plpgsql as $$
				begin perform pg_advisory_xact_lock(818); return null; end $$`,
				`create trigger delivery_runs_a_hold_new_name after insert on delivery_runs for each row
				when (new.repo = 'acme/renamed' and new.run_id = 818)
				execute function hold_new_name_run()`,
			} {
				if _, err := pool.Exec(ctx, sql); err != nil {
					t.Fatal(err)
				}
			}
			gate, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Rollback(ctx)
			if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(818)`); err != nil {
				t.Fatal(err)
			}
			startPass := func() <-chan timedCall {
				return goTimed(func() error {
					return store.RewriteRenamedRepositories(ctx, pool, []store.RepoRename{
						{From: earlier, To: earlierRenamed}, {From: repo, To: renamed},
					}).Err()
				})
			}
			startWrite := func() <-chan timedCall {
				return goTimed(func() error { return UpsertRun(ctx, pool, deployRun(renamed, runID, "written")) })
			}
			var pass, write <-chan timedCall
			if order.passFirst {
				pass = startPass()
				storetest.WaitForLockWaiters(t, gate, 1)
				write = startWrite()
			} else {
				write = startWrite()
				storetest.WaitForLockWaiters(t, gate, 1)
				pass = startPass()
			}
			// The second of the two now waits on the new name's row, which the held first one holds.
			storetest.WaitForLockWaiters(t, gate, 2)
			if err := gate.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			requireNotDeadlocked(t, "the run write under the new name", testwait.Receive(t, "the run write to finish", write).err)
			requireNotDeadlocked(t, "the rename pass", testwait.Receive(t, "the rename pass to finish", pass).err)
			if t.Failed() {
				return
			}
			var runs string
			if err := pool.QueryRow(ctx, `select string_agg(repo || '#' || run_id || ' ' || head_sha, ' | ' order by run_id) from delivery_runs`).Scan(&runs); err != nil {
				t.Fatal(err)
			}
			if want := "acme/renamed#818 written | acme/renamed#819 twin | acme/gadgets#820 earlier"; runs != want {
				t.Errorf("the runs after both = %s; want %s", runs, want)
			}
		})
	}
}

// TestTheRenamePassAndAPullRequestWriteUnderTheNewNameNeverDeadlock: the rename pass moves a pull
// request to the repository's new name while a webhook write (UpsertPullRequest) stores that pull
// request under the new name, in each order. A trigger holds whichever of the two writes the new
// name's row first, once it holds that row and before that row's change trigger runs, and the
// other then starts and waits on that row, so the two overlap. The history also holds a pull
// request of an earlier pair and one whose twin the new name holds: writes that would take the
// change log's lock before the pass meets the pull request if the line made them in statements of
// their own, which is the cycle this test fails on. The pass writes the new name's row in the one
// statement that copies every pair and deletes the collisions (copyPullRequests), before any
// trigger takes that lock: else the write, let on, waits for the lock while the pass waits for the
// write's row, and Postgres refuses one of them as a deadlock (40P01), or the write commits first
// and the pass's move of the pull request to that key is refused as a duplicate (23505).
// Both end with no error, and the pull request is stored once, under the new name, as the write
// wrote it: one the write stored first is a collision, whose row under the old name the pass
// deletes.
func TestTheRenamePassAndAPullRequestWriteUnderTheNewNameNeverDeadlock(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name      string
		passFirst bool
	}{
		{name: "the pass first", passFirst: true},
		{name: "the pull request write first", passFirst: false},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			shared, ctx := deliveryTestPool(t)
			pool := wideTestPool(t, shared)
			const earlier, earlierRenamed = "acme/gizmos", "acme/gadgets"
			const repo, renamed = "acme/widgets", "acme/renamed"
			const number, twinnedNumber, earlierNumber = 825, 826, 827
			merged := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
			pullRequest := func(name string, n int, title string) DeliveryPullRequest {
				pr := changeTestPR(n, merged, title)
				pr.Repo, pr.URL = name, fmt.Sprintf("https://github.com/%s/pull/%d", name, n)
				return pr
			}
			for _, stored := range []DeliveryPullRequest{
				pullRequest(repo, number, "old"),
				pullRequest(repo, twinnedNumber, "old"),
				pullRequest(renamed, twinnedNumber, "twin"),
				pullRequest(earlier, earlierNumber, "earlier"),
			} {
				if err := UpsertPullRequest(ctx, pool, stored); err != nil {
					t.Fatalf("UpsertPullRequest: %v", err)
				}
			}
			// Postgres fires the triggers of one event in the order of their names, and this name
			// sorts before delivery_pull_requests_changed, so the writer it holds has the new name's
			// row and has not yet logged it, whether it inserts that row or moves a row to its key.
			for _, sql := range []string{
				`create function hold_new_name_pull_request() returns trigger language plpgsql as $$
				begin perform pg_advisory_xact_lock(825); return null; end $$`,
				`create trigger delivery_pull_requests_a_hold_new_name after insert or update on delivery_pull_requests for each row
				when (new.repo = 'acme/renamed' and new.number = 825)
				execute function hold_new_name_pull_request()`,
			} {
				if _, err := pool.Exec(ctx, sql); err != nil {
					t.Fatal(err)
				}
			}
			gate, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Rollback(ctx)
			if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(825)`); err != nil {
				t.Fatal(err)
			}
			startPass := func() <-chan timedCall {
				return goTimed(func() error {
					return store.RewriteRenamedRepositories(ctx, pool, []store.RepoRename{
						{From: earlier, To: earlierRenamed}, {From: repo, To: renamed},
					}).Err()
				})
			}
			startWrite := func() <-chan timedCall {
				return goTimed(func() error { return UpsertPullRequest(ctx, pool, pullRequest(renamed, number, "written")) })
			}
			var pass, write <-chan timedCall
			if order.passFirst {
				pass = startPass()
				storetest.WaitForLockWaiters(t, gate, 1)
				write = startWrite()
			} else {
				write = startWrite()
				storetest.WaitForLockWaiters(t, gate, 1)
				pass = startPass()
			}
			// The second of the two now waits on the new name's row, which the held first one holds.
			storetest.WaitForLockWaiters(t, gate, 2)
			if err := gate.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			requireNotDeadlocked(t, "the pull request write under the new name", testwait.Receive(t, "the pull request write to finish", write).err)
			requireNotDeadlocked(t, "the rename pass", testwait.Receive(t, "the rename pass to finish", pass).err)
			if t.Failed() {
				return
			}
			var pullRequests string
			if err := pool.QueryRow(ctx, `select string_agg(repo || '#' || number || ' ' || title || ' ' || url, ' | ' order by number) from delivery_pull_requests`).Scan(&pullRequests); err != nil {
				t.Fatal(err)
			}
			if want := "acme/renamed#825 written https://github.com/acme/renamed/pull/825 | " +
				"acme/renamed#826 twin https://github.com/acme/renamed/pull/826 | " +
				"acme/gadgets#827 earlier https://github.com/acme/gadgets/pull/827"; pullRequests != want {
				t.Errorf("the pull requests after both = %s; want %s", pullRequests, want)
			}
		})
	}
}

// TestARunStoredUnderTheOldNameAfterTheRunsLineLocksStaysForTheNextPass: the rename pass holds at
// its copy of a run under the new name, once its runs line has locked the runs it found under the
// old name and before that line takes the change log's lock, and another writer then stores a run
// under the old name, with jobs or with none, and commits. The line writes only the runs it
// locked and its copies of them, so the pass fails no line, leaves the late run on the old name
// with its jobs, counted among the rows left, and moves the run it locked; the next pass moves the
// late run with its jobs.
func TestARunStoredUnderTheOldNameAfterTheRunsLineLocksStaysForTheNextPass(t *testing.T) {
	t.Parallel()
	for _, late := range []struct {
		name string
		jobs []string
	}{
		{name: "with its jobs", jobs: []string{"build", "test"}},
		{name: "with no job"},
	} {
		t.Run(late.name, func(t *testing.T) {
			t.Parallel()
			shared, ctx := deliveryTestPool(t)
			pool := wideTestPool(t, shared)
			const repo, renamed, lockedID, lateID = "acme/widgets", "acme/renamed", 821, 822
			started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
			if err := UpsertRun(ctx, pool, changeTestRun(lockedID, DeliveryRunKindDeploy, started, started)); err != nil {
				t.Fatalf("UpsertRun: %v", err)
			}
			for _, sql := range []string{
				`create function hold_rename_test_copy() returns trigger language plpgsql as $$
				begin perform pg_advisory_xact_lock(821); return new; end $$`,
				`create trigger hold_rename_test_copy before insert on delivery_runs for each row
				when (new.repo = 'acme/renamed' and new.run_id = 821)
				execute function hold_rename_test_copy()`,
			} {
				if _, err := pool.Exec(ctx, sql); err != nil {
					t.Fatal(err)
				}
			}
			gate, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Rollback(ctx)
			if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(821)`); err != nil {
				t.Fatal(err)
			}
			pairs := []store.RepoRename{{From: repo, To: renamed}}
			first := make(chan store.RepoRenamePass, 1)
			go func() { first <- store.RewriteRenamedRepositories(ctx, pool, pairs) }()
			// The pass now holds at its copy of the run it locked, inside the statement whose
			// triggers take the change log's lock at its end, so the late write can take that lock
			// and commit.
			storetest.WaitForLockWaiters(t, gate, 1)
			finished, success := started.Add(time.Minute), DeliveryJobConclusionSuccess
			jobs := make([]DeliveryRunJob, 0, len(late.jobs))
			for _, name := range late.jobs {
				jobs = append(jobs, DeliveryRunJob{Repo: repo, RunID: lateID, Name: name, StartedAt: &started, CompletedAt: &finished, Conclusion: &success})
			}
			written := goTimed(func() error {
				if err := UpsertRun(ctx, pool, changeTestRun(lateID, DeliveryRunKindDeploy, started, started)); err != nil || len(jobs) == 0 {
					return err
				}
				return UpsertRunJobs(ctx, pool, repo, lateID, jobs, ListedAfterEnd(nil))
			})
			if err := testwait.Receive(t, "the late run's write to finish", written).err; err != nil {
				t.Fatalf("store a run under the old name while the pass holds: %v", err)
			}
			if err := gate.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			// storedUnder says whether the late run is stored under name, and how many jobs it has
			// there.
			storedUnder := func(name string) (bool, int) {
				t.Helper()
				tracked, err := RunTracked(ctx, pool, name, lateID)
				if err != nil {
					t.Fatal(err)
				}
				stored, err := ListRunJobs(ctx, pool, name, lateID)
				if err != nil {
					t.Fatal(err)
				}
				return tracked, len(stored)
			}

			pass := testwait.Receive(t, "the rename pass to finish", first)
			if want := (store.RepoRenamesLeft{Rows: int64(1 + len(jobs)), Counted: true}); pass.Failures != 0 || pass.Left != want {
				t.Errorf("the pass = %+v; want no failure and the late run and its %d jobs left: %+v", pass, len(jobs), want)
			}
			if tracked, stored := storedUnder(repo); !tracked || stored != len(jobs) {
				t.Errorf("the late run under %s after the pass: stored %v with %d jobs; want stored with %d", repo, tracked, stored, len(jobs))
			}
			if moved, err := RunTracked(ctx, pool, renamed, lockedID); err != nil || !moved {
				t.Errorf("run %d stored under %s after the pass = %v, %v; want true", lockedID, renamed, moved, err)
			}

			if again := store.RewriteRenamedRepositories(ctx, pool, pairs); again.Err() != nil {
				t.Errorf("the next pass = %+v: %v", again, again.Err())
			}
			if tracked, stored := storedUnder(renamed); !tracked || stored != len(jobs) {
				t.Errorf("the late run under %s after the next pass: stored %v with %d jobs; want stored with %d", renamed, tracked, stored, len(jobs))
			}
			if tracked, stored := storedUnder(repo); tracked || stored != 0 {
				t.Errorf("the late run under %s after the next pass: stored %v with %d jobs; want neither", repo, tracked, stored)
			}
		})
	}
}

// TestAPullRequestStoredUnderTheOldNameAfterThePullRequestsLineLocksStaysForTheNextPass: the
// rename pass holds at its copy of a pull request under the new name, once its pull requests line
// has locked the rows it found naming the old name and before that line takes the change log's
// lock, and another writer then stores a pull request under the old name and commits. The line
// writes only the rows it locked and its copies of them, so the pass fails no line, moves the pull
// request it locked and leaves the late one as it was written, counted among the rows left; the
// next pass moves the late one.
func TestAPullRequestStoredUnderTheOldNameAfterThePullRequestsLineLocksStaysForTheNextPass(t *testing.T) {
	t.Parallel()
	shared, ctx := deliveryTestPool(t)
	pool := wideTestPool(t, shared)
	const repo, renamed, lockedNumber, lateNumber = "acme/widgets", "acme/renamed", 823, 824
	merged := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	if err := UpsertPullRequest(ctx, pool, changeTestPR(lockedNumber, merged, "Locked")); err != nil {
		t.Fatalf("UpsertPullRequest: %v", err)
	}
	for _, sql := range []string{
		`create function hold_rename_test_pull_request() returns trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock(823); return new; end $$`,
		`create trigger hold_rename_test_pull_request before insert on delivery_pull_requests for each row
		when (new.repo = 'acme/renamed' and new.number = 823)
		execute function hold_rename_test_pull_request()`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	gate, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(ctx)
	if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(823)`); err != nil {
		t.Fatal(err)
	}
	pairs := []store.RepoRename{{From: repo, To: renamed}}
	first := make(chan store.RepoRenamePass, 1)
	go func() { first <- store.RewriteRenamedRepositories(ctx, pool, pairs) }()
	// The pass now holds at its copy of the pull request it locked, inside the statement whose
	// triggers take the change log's lock at its end, so the late write can take that lock and
	// commit.
	storetest.WaitForLockWaiters(t, gate, 1)
	written := goTimed(func() error { return UpsertPullRequest(ctx, pool, changeTestPR(lateNumber, merged, "Late")) })
	if err := testwait.Receive(t, "the late pull request's write to finish", written).err; err != nil {
		t.Fatalf("store a pull request under the old name while the pass holds: %v", err)
	}
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	stored := func() string {
		t.Helper()
		var pullRequests string
		if err := pool.QueryRow(ctx, `select string_agg(repo || '#' || number || ' ' || url, ' | ' order by number) from delivery_pull_requests`).Scan(&pullRequests); err != nil {
			t.Fatal(err)
		}
		return pullRequests
	}

	pass := testwait.Receive(t, "the rename pass to finish", first)
	if want := (store.RepoRenamesLeft{Rows: 1, Counted: true}); pass.Failures != 0 || pass.Left != want {
		t.Errorf("the pass = %+v; want no failure and the late pull request left: %+v", pass, want)
	}
	if got, want := stored(), "acme/renamed#823 https://github.com/acme/renamed/pull/823 | acme/widgets#824 https://github.com/acme/widgets/pull/824"; got != want {
		t.Errorf("the pull requests after the pass = %s; want %s", got, want)
	}

	if again := store.RewriteRenamedRepositories(ctx, pool, pairs); again.Err() != nil {
		t.Errorf("the next pass = %+v: %v", again, again.Err())
	}
	if got, want := stored(), "acme/renamed#823 https://github.com/acme/renamed/pull/823 | acme/renamed#824 https://github.com/acme/renamed/pull/824"; got != want {
		t.Errorf("the pull requests after the next pass = %s; want %s", got, want)
	}
}

// TestAJobsWriteOfARunThatIsGoneAnswersAnError: the rename pass holds a run's row under the
// repository's old name, and a jobs write of that run under the old name waits on that row. The
// pass moves the run to the new name and commits first, so the write finds no row of the run: it
// answers ErrRunGone, naming the run and the repository, and stores no job under either name.
func TestAJobsWriteOfARunThatIsGoneAnswersAnError(t *testing.T) {
	t.Parallel()
	shared, ctx := deliveryTestPool(t)
	pool := wideTestPool(t, shared)
	const repo, renamed, runID = "acme/widgets", "acme/renamed", 817
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	if err := UpsertRun(ctx, pool, changeTestRun(runID, DeliveryRunKindDeploy, started, started)); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	finished, success := started.Add(time.Minute), DeliveryJobConclusionSuccess
	jobs := []DeliveryRunJob{
		{Repo: repo, RunID: runID, Name: "build", StartedAt: &started, CompletedAt: &finished, Conclusion: &success},
		{Repo: repo, RunID: runID, Name: "test", StartedAt: &started, CompletedAt: &finished, Conclusion: &success},
	}
	// Hold the pass at its copy of the run under the new name: by then its runs line has locked
	// the run's row under the old name, and it deletes that row before it commits.
	for _, sql := range []string{
		`create function hold_rename_test_copy() returns trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock(817); return new; end $$`,
		`create trigger hold_rename_test_copy before insert on delivery_runs for each row
		when (new.repo = 'acme/renamed')
		execute function hold_rename_test_copy()`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	gate, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(ctx)
	if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(817)`); err != nil {
		t.Fatal(err)
	}
	pass := goTimed(func() error {
		return store.RewriteRenamedRepositories(ctx, pool, []store.RepoRename{{From: repo, To: renamed}}).Err()
	})
	storetest.WaitForLockWaiters(t, gate, 1)
	write := goTimed(func() error { return UpsertRunJobs(ctx, pool, repo, runID, jobs, ListedAfterEnd(nil)) })
	// The jobs write now waits on the run's row, which the held pass locked first.
	storetest.WaitForLockWaiters(t, gate, 2)
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireNotDeadlocked(t, "the rename pass", testwait.Receive(t, "the rename pass to finish", pass).err)
	err = testwait.Receive(t, "the old-name jobs write to finish", write).err
	if !errors.Is(err, ErrRunGone) {
		t.Errorf("the jobs write of a run the pass moved first answered %v; want ErrRunGone", err)
	} else if message := err.Error(); !strings.Contains(message, repo) || !strings.Contains(message, fmt.Sprint(runID)) {
		t.Errorf("the jobs write's error %q does not name both the run %d and the repository %s", message, runID, repo)
	}
	for _, name := range []string{repo, renamed} {
		stored, err := ListRunJobs(ctx, pool, name, runID)
		if err != nil || len(stored) != 0 {
			t.Errorf("jobs of run %d under %s after the write = %+v, %v; want none", runID, name, stored, err)
		}
	}
	if moved, err := RunTracked(ctx, pool, renamed, runID); err != nil || !moved {
		t.Errorf("run %d stored under %s after the pass = %v, %v; want true", runID, renamed, moved, err)
	}
}

// TestReconcilePrunesChangesOlderThanADay: a successful pass deletes the changes recorded more than
// ChangeRetention ago and keeps the rest.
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
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
	})
	for _, workflow := range []string{"deploy.yml", "pr-checks.yml"} {
		fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2F"+workflow+"/runs", func(w http.ResponseWriter, r *http.Request) {
			mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
		})
	}
	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), unrenamed()).runOnce(ctx)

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
