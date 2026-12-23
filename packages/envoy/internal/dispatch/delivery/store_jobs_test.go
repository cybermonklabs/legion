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

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
// If this test fails because it is brittle, delete it.
func TestACompleteJobsWriteRefusesARunningJob(t *testing.T) {
||||||| 31582146
// TestACompleteJobsWriteRefusesARunningJob: complete is the monotonic run-level flag, so a caller
// cannot set it from a list that still holds a job without its completion.
func TestACompleteJobsWriteRefusesARunningJob(t *testing.T) {
=======
// TestAListingAfterARunEndedThatHoldsARunningJobLeavesItForTheBackfill: a listing made after the
// run ended marks the run's jobs complete only when every job of it has finished, so one that
// still holds a job without its completion stores that job and leaves the run on the backfill's
// list.
func TestAListingAfterARunEndedThatHoldsARunningJobLeavesItForTheBackfill(t *testing.T) {
>>>>>>> f18118e6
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

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
// TestAnEmptyListingStillWritesTheRunRow: GitHub may list no jobs for a run that has not created
// them yet. Such a listing writes no job, but it is still a successful listing: it clears the run's
// jobs-unfetchable mark, and its complete flag reaches the run row.
=======
// TestAnEmptyListingStillWritesTheRunRow: GitHub may list no jobs for a run that has not created
// them yet. Such a listing writes no job, but it is still a successful listing: it clears the run's
// jobs-unfetchable mark, made while the run ran or after it ended. It marks the run's jobs complete
// in neither case, since it proves nothing of the jobs GitHub has still to create.
>>>>>>> f18118e6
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

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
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
// only once the jobs write has queued.
=======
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
// write records no final-listing proof, and the reconcile reads the run's jobs again.
>>>>>>> f18118e6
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

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
	first := goTimed(func() error { return UpsertRunJobs(ctx, pool, "acme/widgets", 813, nil, forward, true) })
||||||| 31582146
	first := goTimed(func() error { return UpsertRunJobs(ctx, pool, "acme/widgets", 813, nil, forward, true) })
	// The first jobs write reaches its first job's update.
=======
	first := goTimed(func() error { return UpsertRunJobs(ctx, pool, "acme/widgets", 813, nil, forward, ListedAfterEnd(nil)) })
	// The first jobs write reaches its first job's update.
>>>>>>> f18118e6
	storetest.WaitForLockWaiters(t, gate, 1)
<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
	second := goTimed(func() error { return UpsertRunJobs(ctx, pool, "acme/widgets", 813, nil, reversed, true) })
||||||| 31582146
	second := goTimed(func() error { return UpsertRunJobs(ctx, pool, "acme/widgets", 813, nil, reversed, true) })
	// The second jobs write queues behind the first write.
=======
	second := goTimed(func() error { return UpsertRunJobs(ctx, pool, "acme/widgets", 813, nil, reversed, ListedAfterEnd(nil)) })
	// The second jobs write queues behind the first write.
>>>>>>> f18118e6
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
	head := goTimed(func() error { return UpsertRunJobs(ctx, pool, repo, runID, nil, jobs, ListedAfterEnd(nil)) })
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
	head := goTimed(func() error { return UpsertRunJobs(ctx, pool, repo, runID, nil, jobs, ListedAfterEnd(nil)) })
	storetest.WaitForLockWaiters(t, reader, 1)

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
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
	})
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
