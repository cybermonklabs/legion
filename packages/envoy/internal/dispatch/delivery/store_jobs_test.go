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
// the run on the backfill's list, so the rest of its jobs are read; a final listing of the attempt,
// read after it ended, takes it off while GitHub lists the run at that attempt.
func TestJobsReadBeforeARunEndsLeaveItForTheBackfill(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	run := changeTestRun(800, DeliveryRunKindDeploy, started, started)
	run.RunAttempt = new(1)
	if err := UpsertRun(ctx, pool, run); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	build := DeliveryRunJob{Repo: "acme/widgets", RunID: 800, Name: "build", StartedAt: &started}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 800, []DeliveryRunJob{build}, false); err != nil {
		t.Fatalf("UpsertRunJobs while running: %v", err)
	}
	jobs, err := ListRunJobs(ctx, pool, "acme/widgets", 800)
	if err != nil {
		t.Fatalf("ListRunJobs while running: %v", err)
	}
	if len(jobs) != 1 || jobs[0].CompletedAt != nil {
		t.Fatalf("jobs while running = %+v, want build without completed_at", jobs)
	}
	finished := started.Add(4 * time.Minute)
	// The run as a pass lists it once attempt 1 has ended.
	listed := []FetchedRun{{RunID: 800, RunAttempt: new(1), CompletedAt: &finished}}
	skip, err := ListRunIDsSkippingJobs(ctx, pool, "acme/widgets", listed, Production{})
	if err != nil {
		t.Fatalf("ListRunIDsSkippingJobs: %v", err)
	}
	if skip[800] {
		t.Fatal("a run whose jobs were read while it ran is skipped, want it listed")
	}
	success := DeliveryJobConclusionSuccess
	run.CompletedAt, run.Conclusion = &finished, new(DeliveryRunConclusionSuccess)
	if err := UpsertRun(ctx, pool, run); err != nil {
		t.Fatalf("UpsertRun once ended: %v", err)
	}
	build.CompletedAt, build.Conclusion = &finished, &success
	if err := upsertRunJobs(ctx, pool, "acme/widgets", 800, []DeliveryRunJob{build}, true, new(1), "", nil); err != nil {
		t.Fatalf("upsertRunJobs once ended: %v", err)
	}
	jobs, err = ListRunJobs(ctx, pool, "acme/widgets", 800)
	if err != nil {
		t.Fatalf("ListRunJobs once ended: %v", err)
	}
	if len(jobs) != 1 || jobs[0].CompletedAt == nil || !jobs[0].CompletedAt.Equal(finished) {
		t.Fatalf("jobs once ended = %+v, want build completed at %v", jobs, finished)
	}
	skip, err = ListRunIDsSkippingJobs(ctx, pool, "acme/widgets", listed, Production{})
	if err != nil {
		t.Fatalf("ListRunIDsSkippingJobs: %v", err)
	}
	if !skip[800] {
		t.Fatal("a run whose final listing of attempt 1 is stored is listed at attempt 1, want it skipped")
	}
}

// TestACompleteJobsWriteRefusesARunningJob: complete is the monotonic run-level flag, so a caller
// cannot set it from a list that still holds a job without its completion.
func TestACompleteJobsWriteRefusesARunningJob(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	if err := UpsertRun(ctx, pool, changeTestRun(802, DeliveryRunKindDeploy, started, started)); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	err := UpsertRunJobs(ctx, pool, "acme/widgets", 802, []DeliveryRunJob{
		{Repo: "acme/widgets", RunID: 802, Name: "widgets-release / widgets-release", StartedAt: &started},
	}, true)
	if err == nil || !strings.Contains(err.Error(), "widgets-release / widgets-release") {
		t.Fatalf("UpsertRunJobs complete with a running job = %v, want an error naming the job", err)
	}
	jobs, err := ListRunJobs(ctx, pool, "acme/widgets", 802)
	if err != nil || len(jobs) != 0 {
		t.Fatalf("jobs after refused complete write = %+v, %v; want none", jobs, err)
	}
	skip, err := ListRunIDsSkippingJobs(ctx, pool, "acme/widgets", []FetchedRun{{RunID: 802, RunAttempt: new(1), CompletedAt: &started}}, Production{})
	if err != nil || skip[802] {
		t.Fatalf("backfill skips run after refused complete write (%v), want it listed", err)
	}
}

// TestALateReadNeverUndoesAFinishedJob: a read taken while the run ran, landing after one taken
// once it ended, keeps every finished job and the run's completeness, and logs no change.
func TestALateReadNeverUndoesAFinishedJob(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	if err := UpsertRun(ctx, pool, changeTestRun(801, DeliveryRunKindDeploy, started, started)); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	finished := started.Add(20 * time.Minute)
	success := DeliveryJobConclusionSuccess
	production := "widgets-release / widgets-release"
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 801, []DeliveryRunJob{
		{Repo: "acme/widgets", RunID: 801, Name: "build", StartedAt: &started, CompletedAt: &finished, Conclusion: &success},
		{Repo: "acme/widgets", RunID: 801, Name: production, StartedAt: &started, CompletedAt: &finished, Conclusion: &success},
	}, true); err != nil {
		t.Fatalf("UpsertRunJobs finished: %v", err)
	}
	before := latestChange(t, ctx, pool)

	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 801, []DeliveryRunJob{
		{Repo: "acme/widgets", RunID: 801, Name: production, StartedAt: &started},
	}, false); err != nil {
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
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 806, []DeliveryRunJob{running}, false); err != nil {
		t.Fatalf("store running job: %v", err)
	}
	finished := started.Add(10 * time.Minute)
	success := DeliveryJobConclusionSuccess
	running.CompletedAt, running.Conclusion, running.ApplyStepConclusion = &finished, &success, &success
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 806, []DeliveryRunJob{running}, true); err != nil {
		t.Fatalf("store finished job: %v", err)
	}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 806, []DeliveryRunJob{{
		Repo: "acme/widgets", RunID: 806, Name: running.Name, StartedAt: &started, ApplyStep: new(step),
	}}, false); err != nil {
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

// TestALaterAttemptsJobReplacesAnEarlierAttemptsAndNeverTheReverse: a re-run runs a job of the same
// name again. The re-run's listing stores that job running in place of the earlier attempt's
// finished one, and keeps the job the re-run did not run again, which it lists as the earlier
// attempt ran it. A listing of the earlier attempt that lands after the re-run's moves nothing back,
// though its job is finished, and within the re-run a finished job stays finished.
func TestALaterAttemptsJobReplacesAnEarlierAttemptsAndNeverTheReverse(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	if err := UpsertRun(ctx, pool, changeTestRun(807, DeliveryRunKindDeploy, started, started)); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	ended, rerun := started.Add(10*time.Minute), started.Add(time.Hour)
	rerunEnded := rerun.Add(10 * time.Minute)
	listed := func(name string, attempt int, start time.Time, end *time.Time, conclusion string) FetchedJob {
		job := FetchedJob{Name: name, Status: "in_progress", RunAttempt: &attempt, StartedAt: &start}
		if end != nil {
			job.Status, job.CompletedAt, job.Conclusion = "completed", end, &conclusion
		}
		return job
	}
	build, failed := listed("build", 1, started, &ended, "success"), listed("test", 1, started, &ended, "failure")
	running, passed := listed("test", 2, rerun, nil, ""), listed("test", 2, rerun, &rerunEnded, "success")
	write := func(what string, fetched ...FetchedJob) {
		t.Helper()
		jobs := RunJobs("acme/widgets", 807, fetched, Production{})
		if err := UpsertRunJobs(ctx, pool, "acme/widgets", 807, jobs, JobsComplete(jobs)); err != nil {
			t.Fatalf("store %s: %v", what, err)
		}
	}
	stored := func(name string) DeliveryRunJob {
		t.Helper()
		jobs, err := ListRunJobs(ctx, pool, "acme/widgets", 807)
		if err != nil {
			t.Fatalf("ListRunJobs: %v", err)
		}
		for _, job := range jobs {
			if job.Name == name {
				return job
			}
		}
		t.Fatalf("run 807 holds no job %q: %+v", name, jobs)
		return DeliveryRunJob{}
	}
	stillRunning := func(after string) {
		t.Helper()
		if job := stored("test"); job.CompletedAt != nil || job.Conclusion != nil || job.StartedAt == nil || !job.StartedAt.Equal(rerun) {
			t.Fatalf("test after %s = %+v, want the re-run's job running since %v", after, job, rerun)
		}
	}

	write("the first attempt's listing", build, failed)
	write("the re-run's listing", build, running)
	stillRunning("the re-run's listing")
	write("a listing of the first attempt that landed late", build, failed)
	stillRunning("a listing of the first attempt that landed late")
	write("the re-run's listing once it ended", build, passed)
	write("a listing of the re-run while it ran that landed late", build, running)
	if job := stored("test"); job.Conclusion == nil || *job.Conclusion != DeliveryJobConclusionSuccess || job.CompletedAt == nil || !job.CompletedAt.Equal(rerunEnded) {
		t.Fatalf("test after a late listing of the re-run while it ran = %+v, want the re-run's success at %v", job, rerunEnded)
	}
	if job := stored("build"); job.Conclusion == nil || *job.Conclusion != DeliveryJobConclusionSuccess || job.CompletedAt == nil || !job.CompletedAt.Equal(ended) {
		t.Fatalf("build, which the re-run did not run again, = %+v, want the first attempt's success at %v", job, ended)
	}
}

// TestAListingThatRepeatsAJobNameStoresItAsWritingEachInTurn: two jobs of one run may share a name,
// and the one statement that writes a run's jobs folds them by the rule a write follows, so a
// finished one wins over an unfinished one of the same attempt whichever GitHub listed first, and a
// later attempt's wins over an earlier attempt's, finished or not.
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
	}, false); err != nil {
		t.Fatalf("UpsertRunJobs with a repeated name: %v", err)
	}
	jobs, err := ListRunJobs(ctx, pool, "acme/widgets", 804)
	if err != nil {
		t.Fatalf("ListRunJobs: %v", err)
	}
	if len(jobs) != 1 || jobs[0].CompletedAt == nil || !jobs[0].CompletedAt.Equal(finished) {
		t.Fatalf("jobs after a repeated name = %+v, want one test job completed at %v", jobs, finished)
	}

	if err := UpsertRun(ctx, pool, changeTestRun(808, DeliveryRunKindDeploy, started, started)); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	rerun := started.Add(time.Hour)
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 808, RunJobs("acme/widgets", 808, []FetchedJob{
		{Name: "test", Status: "in_progress", RunAttempt: new(2), StartedAt: &rerun},
		{Name: "test", Status: "completed", RunAttempt: new(1), StartedAt: &started, CompletedAt: &finished, Conclusion: new("success")},
	}, Production{}), false); err != nil {
		t.Fatalf("UpsertRunJobs with a name repeated across attempts: %v", err)
	}
	if jobs, err = ListRunJobs(ctx, pool, "acme/widgets", 808); err != nil {
		t.Fatalf("ListRunJobs: %v", err)
	}
	if len(jobs) != 1 || jobs[0].CompletedAt != nil || jobs[0].StartedAt == nil || !jobs[0].StartedAt.Equal(rerun) {
		t.Fatalf("jobs after a name repeated across attempts = %+v, want one test job running since %v", jobs, rerun)
	}
}

// TestFillingAJobsAttemptAloneLogsNoChange: a job row that names no attempt, as every row stored
// before the column does, takes the attempt of a listing that names the job again as it was, and
// the write logs no change, since no reader of the run shows the attempt.
func TestFillingAJobsAttemptAloneLogsNoChange(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	if err := UpsertRun(ctx, pool, changeTestRun(809, DeliveryRunKindDeploy, started, started)); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	finished := started.Add(4 * time.Minute)
	build := FetchedJob{Name: "build", Status: "completed", StartedAt: &started, CompletedAt: &finished, Conclusion: new("success")}
	write := func(what string) {
		t.Helper()
		jobs := RunJobs("acme/widgets", 809, []FetchedJob{build}, Production{})
		if err := UpsertRunJobs(ctx, pool, "acme/widgets", 809, jobs, true); err != nil {
			t.Fatalf("store %s: %v", what, err)
		}
	}
	write("build with no attempt")
	before := latestChange(t, ctx, pool)
	build.RunAttempt = new(1)
	write("build with its attempt")
	var attempt *int
	if err := pool.QueryRow(ctx, `select run_attempt from delivery_run_jobs where repo = 'acme/widgets' and run_id = 809 and name = 'build'`).Scan(&attempt); err != nil {
		t.Fatalf("read build's attempt: %v", err)
	}
	if attempt == nil || *attempt != 1 {
		t.Fatalf("build's attempt after a listing named it = %v, want 1", attempt)
	}
	if changes := changesAfter(t, ctx, pool, before); len(changes) != 0 {
		t.Fatalf("filling build's attempt alone logged %+v, want no change", changes)
	}
}

// TestAnEmptyListingStillWritesTheRunRow: GitHub may list no jobs for a run that has not created
// them yet. Such a listing writes no job, but it is still a successful listing: it clears the run's
// jobs-unfetchable mark, and its complete flag reaches the run row.
func TestAnEmptyListingStillWritesTheRunRow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	if err := UpsertRun(ctx, pool, changeTestRun(805, DeliveryRunKindDeploy, started, started)); err != nil {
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

	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 805, nil, false); err != nil {
		t.Fatalf("UpsertRunJobs with an empty listing: %v", err)
	}
	if unfetchable, complete := runRow(); unfetchable || complete {
		t.Fatalf("run after an empty listing: unfetchable %v, jobs_complete %v; want false and false", unfetchable, complete)
	}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 805, nil, true); err != nil {
		t.Fatalf("UpsertRunJobs with an empty complete listing: %v", err)
	}
	if _, complete := runRow(); !complete {
		t.Fatal("jobs_complete after an empty complete listing = false, want true")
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
// only once the jobs write has queued.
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
	go func() { jobsDone <- UpsertRunJobs(ctx, jobsPool, "acme/widgets", 803, jobs, true) }()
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
	if completed == nil || !completed.Equal(finished) || !complete {
		t.Fatalf("run after both writes: completed_at %v, jobs_complete %v; want %v and true", completed, complete, finished)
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
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 813, running, false); err != nil {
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

	first := goTimed(func() error { return UpsertRunJobs(ctx, pool, "acme/widgets", 813, forward, true) })
	// The first jobs write reaches its first job's update.
	storetest.WaitForLockWaiters(t, gate, 1)
	second := goTimed(func() error { return UpsertRunJobs(ctx, pool, "acme/widgets", 813, reversed, true) })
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
	if err := UpsertRunJobs(ctx, pool, run.Repo, runID, jobs, false); err != nil {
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
	head := goTimed(func() error { return UpsertRunJobs(ctx, pool, repo, runID, jobs, true) })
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
	head := goTimed(func() error { return UpsertRunJobs(ctx, pool, repo, runID, jobs, true) })
	storetest.WaitForLockWaiters(t, reader, 1)

	err = reader.QueryRow(ctx, lockJob, repo, runID, "test").Scan(new(int))
	requireNotDeadlocked(t, "the reader locking the next job", err)
	_ = reader.Rollback(ctx)
	requireNotDeadlocked(t, "the jobs write", testwait.Receive(t, "the jobs write to finish", head).err)
}

// TestAJobsWriteOfARunThatIsNotStoredAnswersAnError: a jobs write of a run whose row is not
// stored under the repository and id it names finds no row of the run: it answers ErrRunGone,
// naming the run and the repository, and stores no job.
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
	err := UpsertRunJobs(ctx, pool, repo, runID, jobs, true)
	if !errors.Is(err, ErrRunGone) {
		t.Errorf("the jobs write of a run that is not stored answered %v; want ErrRunGone", err)
	} else if message := err.Error(); !strings.Contains(message, repo) || !strings.Contains(message, fmt.Sprint(runID)) {
		t.Errorf("the jobs write's error %q does not name both the run %d and the repository %s", message, runID, repo)
	}
	if stored, err := ListRunJobs(ctx, pool, repo, runID); err != nil || len(stored) != 0 {
		t.Errorf("jobs of run %d under %s after the write = %+v, %v; want none", runID, repo, stored, err)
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
