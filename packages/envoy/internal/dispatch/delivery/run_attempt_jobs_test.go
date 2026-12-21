package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// attemptRunID is the deploy run the rows of this file re-run.
const attemptRunID = 950

// attemptStart is when the run's attempt starts: each attempt starts an hour after the one before.
func attemptStart(attempt int) time.Time {
	return time.Date(2026, 12, 1, attempt, 0, 0, 0, time.UTC)
}

// attemptRun is the run's row at attempt, concluded where ended says so.
func attemptRun(attempt int, ended bool) DeliveryRun {
	run := changeTestRun(attemptRunID, DeliveryRunKindDeploy, attemptStart(1).Add(-time.Minute), attemptStart(attempt))
	run.HeadSHA = fmt.Sprintf("%040x", attemptRunID)
	run.CreatedAt = new(attemptStart(1))
	run.HeadBranch, run.Event = new("main"), new("push")
	run.RunAttempt = new(attempt)
	if ended {
		run.CompletedAt = new(attemptStart(attempt).Add(10 * time.Minute))
		run.Conclusion = new(DeliveryRunConclusionSuccess)
	}
	return run
}

// attemptJobs is the complete listing of the run's jobs at attempt: the same two names at every
// attempt, each ending at a time of that attempt alone.
func attemptJobs(attempt int) []DeliveryRunJob {
	start := attemptStart(attempt)
	conclusion := DeliveryJobConclusionSuccess
	if attempt == 1 {
		conclusion = DeliveryJobConclusionFailure
	}
	return []DeliveryRunJob{
		{Repo: "acme/widgets", RunID: attemptRunID, Name: "build", RunAttempt: &attempt, StartedAt: new(start), CompletedAt: new(start.Add(4 * time.Minute)), Conclusion: new(DeliveryJobConclusionSuccess)},
		{Repo: "acme/widgets", RunID: attemptRunID, Name: "widgets-release / widgets-release", RunAttempt: &attempt, StartedAt: new(start.Add(5 * time.Minute)), CompletedAt: new(start.Add(9 * time.Minute)), Conclusion: &conclusion},
	}
}

// attemptGitHub is a fake GitHub whose deploy workflow lists the run at the attempt the row sets,
// concluded, and answers that attempt's jobs, counting the reads of the run's jobs.
type attemptGitHub struct {
	*fakeGitHub
	attempt  atomic.Int32
	jobReads atomic.Int32
}

func newAttemptGitHub(t *testing.T, attempt int) *attemptGitHub {
	t.Helper()
	fake := &attemptGitHub{fakeGitHub: newFakeGitHub(t)}
	fake.attempt.Store(int32(attempt))
	answerGitHub(t, fake.fakeGitHub, map[string]http.HandlerFunc{
		deployRunsRoute: func(w http.ResponseWriter, _ *http.Request) {
			attempt := int(fake.attempt.Load())
			run := attemptRun(attempt, true)
			mustEncode(t, w, map[string]any{"total_count": 1, "workflow_runs": []map[string]any{{
				"id": attemptRunID, "run_attempt": attempt, "head_sha": run.HeadSHA, "html_url": run.URL,
				"status": "completed", "conclusion": "success", "head_branch": "main", "event": "push",
				"created_at": run.CreatedAt.Format(time.RFC3339), "run_started_at": run.StartedAt.Format(time.RFC3339),
				"updated_at": run.CompletedAt.Format(time.RFC3339), "head_commit": map[string]any{"timestamp": run.HeadCommitAt.Format(time.RFC3339)},
				"pull_requests": []any{},
			}}})
		},
		fmt.Sprintf("GET /repos/acme/widgets/actions/runs/%d/jobs", attemptRunID): func(w http.ResponseWriter, _ *http.Request) {
			fake.jobReads.Add(1)
			listed := []map[string]any{}
			for _, job := range attemptJobs(int(fake.attempt.Load())) {
				listed = append(listed, map[string]any{
					"name": job.Name, "run_attempt": *job.RunAttempt, "status": "completed", "conclusion": string(*job.Conclusion),
					"started_at": job.StartedAt.Format(time.RFC3339), "completed_at": job.CompletedAt.Format(time.RFC3339),
				})
			}
			mustEncode(t, w, map[string]any{"total_count": len(listed), "jobs": listed})
		},
	})
	return fake
}

// pass runs one reconcile pass against the fake and answers how many times it read the run's jobs.
func (f *attemptGitHub) pass(ctx context.Context, pool *store.Pool) int32 {
	before := f.jobReads.Load()
	NewReconcile(pool, f.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)
	return f.jobReads.Load() - before
}

// runJobsProof reads the run's jobs_complete and jobs_complete_attempt.
func runJobsProof(t *testing.T, ctx context.Context, pool *store.Pool) (bool, *int) {
	t.Helper()
	var complete bool
	var attempt *int
	if err := pool.QueryRow(ctx, `select jobs_complete, jobs_complete_attempt from delivery_runs where repo = 'acme/widgets' and run_id = $1`,
		attemptRunID).Scan(&complete, &attempt); err != nil {
		t.Fatalf("read the jobs proof of run %d: %v", attemptRunID, err)
	}
	return complete, attempt
}

// requireJobsProof fails t unless the run's proof is complete for attempt, or, where attempt is
// nil, is no proof at all: jobs_complete false and no attempt.
func requireJobsProof(t *testing.T, ctx context.Context, pool *store.Pool, attempt *int, when string) {
	t.Helper()
	complete, stored := runJobsProof(t, ctx, pool)
	if attempt == nil {
		if complete || stored != nil {
			t.Fatalf("%s: jobs_complete %t, jobs_complete_attempt %v; want false and null", when, complete, describeAttempt(stored))
		}
		return
	}
	if !complete || stored == nil || *stored != *attempt {
		t.Fatalf("%s: jobs_complete %t, jobs_complete_attempt %v; want true and %d", when, complete, describeAttempt(stored), *attempt)
	}
}

func describeAttempt(attempt *int) string {
	if attempt == nil {
		return "null"
	}
	return fmt.Sprint(*attempt)
}

// storedJobsAttempt answers the attempt whose listing the run's stored jobs are, by when each
// ended, 0 for none stored and -1 for jobs no single attempt listed.
func storedJobsAttempt(t *testing.T, ctx context.Context, pool *store.Pool) int {
	t.Helper()
	stored, err := ListRunJobs(ctx, pool, "acme/widgets", attemptRunID)
	if err != nil {
		t.Fatalf("list the jobs of run %d: %v", attemptRunID, err)
	}
	if len(stored) == 0 {
		return 0
	}
	ended := func(jobs []DeliveryRunJob) []string {
		times := make([]string, 0, len(jobs))
		for _, job := range jobs {
			times = append(times, job.Name+"@"+job.CompletedAt.UTC().Format(time.RFC3339))
		}
		slices.Sort(times)
		return times
	}
	for attempt := 1; attempt <= 2; attempt++ {
		if slices.Equal(ended(stored), ended(attemptJobs(attempt))) {
			return attempt
		}
	}
	return -1
}

// TestARerunAfterACompletedAttemptIsReadAgain: attempt 1's jobs are read complete, then a re-run
// starts attempt 2. The re-run's write of the run proves no jobs of attempt 2, so the row keeps no
// proof, and the next reconcile pass reads attempt 2's jobs from GitHub and stores them in place
// of attempt 1's, proved for attempt 2. A run write that kept attempt 1's proof across the re-run
// fails at the first check, and a pass that took that proof for attempt 2 would read nothing.
func TestARerunAfterACompletedAttemptIsReadAgain(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	if err := UpsertRun(ctx, pool, attemptRun(1, true)); err != nil {
		t.Fatalf("store attempt 1: %v", err)
	}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", attemptRunID, new(1), attemptJobs(1), true); err != nil {
		t.Fatalf("store attempt 1's jobs: %v", err)
	}
	requireJobsProof(t, ctx, pool, new(1), "after attempt 1's complete listing")

	if err := UpsertRun(ctx, pool, attemptRun(2, false)); err != nil {
		t.Fatalf("store attempt 2's start: %v", err)
	}
	requireJobsProof(t, ctx, pool, nil, "after the re-run started attempt 2")

	fake := newAttemptGitHub(t, 2)
	if reads := fake.pass(ctx, pool); reads != 1 {
		t.Fatalf("the pass after the re-run read the run's jobs %d times; want 1", reads)
	}
	if got := storedJobsAttempt(t, ctx, pool); got != 2 {
		t.Fatalf("the run's stored jobs are attempt %d's after the pass; want attempt 2's", got)
	}
	requireJobsProof(t, ctx, pool, new(2), "after the pass")
}

// TestAnOldAttemptsReadFinishingAfterTheNewAttemptStartedProvesNothing: a read of attempt 1's
// jobs that lands after attempt 2 started preserves historical evidence but cannot update
// the current jobs or proof. The next pass reads and stores attempt 2.
func TestAnOldAttemptsReadFinishingAfterTheNewAttemptStartedProvesNothing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	if err := UpsertRun(ctx, pool, attemptRun(1, true)); err != nil {
		t.Fatalf("store attempt 1: %v", err)
	}
	// A reader read attempt 1 and listed its jobs; before its write lands, the re-run's start is
	// stored.
	if err := UpsertRun(ctx, pool, attemptRun(2, false)); err != nil {
		t.Fatalf("store attempt 2's start: %v", err)
	}
	delivery := withDeliveryID(ctx, "late-attempt-1")
	err := UpsertRunJobs(delivery, pool, "acme/widgets", attemptRunID, new(1), attemptJobs(1), true)
	if !errors.Is(err, ErrRunAttemptMoved) {
		t.Fatalf("attempt 1's late jobs write answered %v; want ErrRunAttemptMoved", err)
	}
	if message := err.Error(); !strings.Contains(message, "acme/widgets") || !strings.Contains(message, fmt.Sprint(attemptRunID)) {
		t.Errorf("the late write's error %q does not name the run %d and the repository acme/widgets", message, attemptRunID)
	}
	if got := storedJobsAttempt(t, ctx, pool); got != 0 {
		t.Fatalf("attempt 1's late write stored the jobs of attempt %d; want none stored", got)
	}
	requireJobsProof(t, ctx, pool, nil, "after attempt 1's late write")
	replay := attemptJobs(1)
	replay[0].Name = "replay must not be stored"
	if err := UpsertRunJobs(delivery, pool, "acme/widgets", attemptRunID, new(1), replay, true); err != nil {
		t.Fatalf("the same delivery was not deduplicated: %v", err)
	}
	var observed int
	if err := pool.QueryRow(ctx, `select count(*) from delivery_job_observations where repo = 'acme/widgets' and run_id = $1 and listing_attempt = 1`,
		attemptRunID).Scan(&observed); err != nil || observed != len(attemptJobs(1)) {
		t.Fatalf("attempt 1's late write left %d historical observations, %v; want both jobs", observed, err)
	}

	fake := newAttemptGitHub(t, 2)
	if reads := fake.pass(ctx, pool); reads != 1 {
		t.Fatalf("the pass read the run's jobs %d times; want 1", reads)
	}
	if got := storedJobsAttempt(t, ctx, pool); got != 2 {
		t.Fatalf("the run's stored jobs are attempt %d's after the pass; want attempt 2's", got)
	}
	requireJobsProof(t, ctx, pool, new(2), "after the pass")
	if err := pool.QueryRow(ctx, `select count(*) from delivery_job_observations where repo = 'acme/widgets' and run_id = $1 and listing_attempt = 2`,
		attemptRunID).Scan(&observed); err != nil || observed != len(attemptJobs(2)) {
		t.Fatalf("attempt 2's read left %d observations, %v; want both jobs", observed, err)
	}
}

// olderRunJobsStatement is the statement with which the release before this one writes a run's
// jobs (UpsertRunJobs at cybermonklabs/legion 178cdb14), as written there: it writes jobs of
// whatever attempt its caller listed and keeps jobs_complete once set. While both releases run,
// a replica of that release writes through it.
const olderRunJobsStatement = `
		with locked as materialized (
			select repo, run_id from delivery_runs where repo = $1 and run_id = $2 for no key update
		), run as (
			update delivery_runs r
			set jobs_unfetchable_at = null, jobs_unfetchable_reason = null, jobs_complete = r.jobs_complete or $9
			from locked
			where r.repo = locked.repo and r.run_id = locked.run_id
		), job_rows as (
			insert into delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion, apply_step, apply_step_conclusion)
			select locked.repo, locked.run_id, job.name, job.started_at, job.completed_at, job.conclusion, job.apply_step, job.apply_step_conclusion
			from locked cross join unnest($3::text[], $4::timestamptz[], $5::timestamptz[], $6::text[], $7::text[], $8::text[])
				as job (name, started_at, completed_at, conclusion, apply_step, apply_step_conclusion)
			order by job.name collate "C"
			on conflict (repo, run_id, name) do update set
				started_at = excluded.started_at,
				completed_at = excluded.completed_at,
				conclusion = excluded.conclusion,
				apply_step = excluded.apply_step,
				apply_step_conclusion = excluded.apply_step_conclusion
			where delivery_run_jobs.completed_at is null or excluded.completed_at is not null
		)
		select exists (select 1 from locked)
	`

// writeRunJobsAsTheOlderRelease writes jobs, each of a name of its own, through
// olderRunJobsStatement.
func writeRunJobsAsTheOlderRelease(t *testing.T, ctx context.Context, pool *store.Pool, jobs []DeliveryRunJob, complete bool) {
	t.Helper()
	var names []string
	var started, completed []*time.Time
	var conclusions, steps, stepConclusions []*string
	for _, job := range jobs {
		names, started, completed = append(names, job.Name), append(started, job.StartedAt), append(completed, job.CompletedAt)
		var conclusion *string
		if job.Conclusion != nil {
			conclusion = new(string(*job.Conclusion))
		}
		conclusions, steps, stepConclusions = append(conclusions, conclusion), append(steps, job.ApplyStep), append(stepConclusions, nil)
	}
	var found bool
	if err := pool.QueryRow(ctx, olderRunJobsStatement, "acme/widgets", int64(attemptRunID), names, started, completed,
		conclusions, steps, stepConclusions, complete).Scan(&found); err != nil || !found {
		t.Fatalf("write the jobs as the release before: found %t, %v", found, err)
	}
}

// TestAnOlderWritersStaleJobsAfterACompleteProofAreReadAgain: attempt 2's jobs are proved
// complete, and then a replica of the release before writes attempt 1's jobs over them, through
// the statement that release writes with, leaving jobs_complete true and the proof's attempt 2 in
// place. This release reads no proof, so its next pass reads attempt 2's jobs from GitHub and
// stores them again. A pass that took the proof as standing would skip the read and keep attempt
// 1's jobs.
func TestAnOlderWritersStaleJobsAfterACompleteProofAreReadAgain(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	if err := UpsertRun(ctx, pool, attemptRun(2, true)); err != nil {
		t.Fatalf("store attempt 2: %v", err)
	}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", attemptRunID, new(2), attemptJobs(2), true); err != nil {
		t.Fatalf("store attempt 2's jobs: %v", err)
	}
	requireJobsProof(t, ctx, pool, new(2), "after attempt 2's complete listing")

	writeRunJobsAsTheOlderRelease(t, ctx, pool, attemptJobs(1), true)
	if got := storedJobsAttempt(t, ctx, pool); got != 1 {
		t.Fatalf("the older release's write left the jobs of attempt %d; want attempt 1's, over attempt 2's", got)
	}
	requireJobsProof(t, ctx, pool, new(2), "after the older release's write")

	fake := newAttemptGitHub(t, 2)
	if reads := fake.pass(ctx, pool); reads != 1 {
		t.Fatalf("the pass read the run's jobs %d times; want 1, attempt 2's from GitHub", reads)
	}
	if got := storedJobsAttempt(t, ctx, pool); got != 2 {
		t.Fatalf("the run's stored jobs are attempt %d's after the pass; want attempt 2's", got)
	}
	requireJobsProof(t, ctx, pool, new(2), "after the pass")
}

// TestAJobReadOfARerunRunStoresItsJobsAsOfTheStoredAttempt: a job event names no attempt, so the
// job intake writes its listing as of the attempt the run's row names. Run 500 is stored at its
// second attempt, and the read stores the listing and proves it for attempt 2. A read that wrote
// its listing as of no attempt would store nothing.
func TestAJobReadOfARerunRunStoresItsJobsAsOfTheStoredAttempt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	run := changeTestRun(500, DeliveryRunKindDeploy, started.Add(-time.Minute), started)
	run.RunAttempt = new(2)
	if err := UpsertRun(ctx, pool, run); err != nil {
		t.Fatalf("store run 500 at attempt 2: %v", err)
	}
	fake := newJobsFake(t)
	jobs := newJobIntake(tuningFor(t), intakeTestClient(t), pool, deliveryTestLeases(t, pool), fake.newTestClient(), fakeIntakeClock(), loadedSettingsCache(t, ctx, pool))
	jobs.read(ctx, runKey{repo: "acme/widgets", runID: 500})

	if calls := fake.calls.Load(); calls != 1 {
		t.Fatalf("jobs reads = %d, want 1", calls)
	}
	stored, err := ListRunJobs(ctx, pool, "acme/widgets", 500)
	if err != nil || len(stored) != 2 {
		t.Fatalf("run 500's stored jobs = %+v, %v; want the two listed", stored, err)
	}
	var complete bool
	var attempt *int
	if err := pool.QueryRow(ctx, `select jobs_complete, jobs_complete_attempt from delivery_runs where repo = 'acme/widgets' and run_id = 500`).Scan(&complete, &attempt); err != nil {
		t.Fatalf("read run 500's proof: %v", err)
	}
	if !complete || attempt == nil || *attempt != 2 {
		t.Fatalf("run 500's jobs_complete %t, jobs_complete_attempt %s; want true and 2", complete, describeAttempt(attempt))
	}
}
