package delivery

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A replica that writes jobs as an earlier release did marks them complete but proves no attempt, so
// it authorizes no skip: the import of the run's creation window, which lists the run completed,
// reads its attempt's jobs once and stores them with the proof, and the next import of the window
// reads none.
func TestAReplicaUsingLegacyJobWritesCannotAuthorizeASkip(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	const runID = 1000
	github := newStoredJobsGitHub(t)
	reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())
	if err := UpsertRun(ctx, pool, runningCheckRun(runID, 1, "2024-01-01T02:00:00Z")); err != nil {
		t.Fatalf("store the running run: %v", err)
	}

	storeLegacyFinishedBuildListing(t, ctx, pool, runID)
	requireStoredJob(t, ctx, pool, runID, "build", DeliveryJobConclusionSuccess, "2024-01-01T02:05:00Z")
	var complete bool
	var finalAttempt *int
	if err := pool.QueryRow(ctx, `select jobs_complete, jobs_final_attempt from delivery_runs where repo = 'acme/widgets' and run_id = $1`, runID).Scan(&complete, &finalAttempt); err != nil {
		t.Fatalf("read the old replica's job-listing markers: %v", err)
	}
	if !complete || finalAttempt != nil {
		t.Fatalf("the old replica left jobs_complete %v and jobs_final_attempt %v, want true and null", complete, finalAttempt)
	}

	github.list(listedRun(runID, 1, "2024-01-01T02:00:00Z", "2024-01-01T02:10:00Z"))
	github.answerJobs(runID,
		listedJob("build", "2024-01-01T02:00:00Z", "2024-01-01T02:05:00Z", "success"),
		listedJob("release", "2024-01-01T02:06:00Z", "2024-01-01T02:09:00Z", "success"))
	requireStoredJobsBackfill(t, ctx, reconcile, settings.Production())
	if got := github.requestsOf(runID); got != 1 {
		t.Fatalf("the pass after the legacy write made %d jobs requests, want 1", got)
	}
	requireStoredJob(t, ctx, pool, runID, "release", DeliveryJobConclusionSuccess, "2024-01-01T02:09:00Z")
	requireStoredFinalJobAttempt(t, ctx, pool, runID, 1)

	requireStoredJobsBackfill(t, ctx, reconcile, settings.Production())
	if got := github.requestsOf(runID); got != 1 {
		t.Fatalf("the unchanged pass brought the jobs request count to %d, want it to remain 1", got)
	}
	requireStoredJob(t, ctx, pool, runID, "release", DeliveryJobConclusionSuccess, "2024-01-01T02:09:00Z")
}

// A replica that writes the run as an earlier release did moves it to attempt 2 and keeps attempt
// 1's final-listing proof, which proves nothing of attempt 2: the import of the run's creation
// window that lists attempt 2 completed reads its jobs and stores them with attempt 2's proof, and
// the next import of the window reads none.
func TestALegacyNextAttemptWriteCannotReuseFinalJobProof(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	const runID = 1001
	github := newStoredJobsGitHub(t)
	reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())
	github.endAttempt1WithReleaseFailed(runID)
	requireStoredJobsBackfill(t, ctx, reconcile, settings.Production())
	if got := github.requestsOf(runID); got != 1 {
		t.Fatalf("the pass that stored attempt 1 made %d jobs requests, want 1", got)
	}
	requireStoredJob(t, ctx, pool, runID, "release", DeliveryJobConclusionFailure, "2024-01-01T02:09:00Z")
	requireStoredFinalJobAttempt(t, ctx, pool, runID, 1)

	run := runningCheckRun(runID, 2, "2024-01-01T02:20:00Z")
	if _, err := pool.Exec(ctx, `
		insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, created_at, completed_at, conclusion, url, head_branch, event, run_attempt)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		on conflict (repo, run_id) do update set
			kind = excluded.kind,
			pr_number = excluded.pr_number,
			head_sha = excluded.head_sha,
			head_commit_at = excluded.head_commit_at,
			started_at = excluded.started_at,
			created_at = excluded.created_at,
			completed_at = excluded.completed_at,
			conclusion = excluded.conclusion,
			url = excluded.url,
			head_branch = excluded.head_branch,
			event = excluded.event,
			run_attempt = excluded.run_attempt
	`, run.Repo, run.RunID, string(run.Kind), run.PRNumber, run.HeadSHA, run.HeadCommitAt, run.StartedAt, run.CreatedAt, run.CompletedAt, nil, run.URL, run.HeadBranch, run.Event, run.RunAttempt); err != nil {
		t.Fatalf("store attempt 2 through the old run upsert: %v", err)
	}
	var storedAttempt, finalAttempt int
	var complete bool
	if err := pool.QueryRow(ctx, `select run_attempt, jobs_complete, jobs_final_attempt from delivery_runs where repo = 'acme/widgets' and run_id = $1`, runID).Scan(&storedAttempt, &complete, &finalAttempt); err != nil {
		t.Fatalf("read the old replica's next-attempt write: %v", err)
	}
	if storedAttempt != 2 || !complete || finalAttempt != 1 {
		t.Fatalf("the old replica left run_attempt %d, jobs_complete %v, jobs_final_attempt %d, want 2, true, 1", storedAttempt, complete, finalAttempt)
	}

	github.endAttempt2WithReleaseSucceeded(runID)
	requireStoredJobsBackfill(t, ctx, reconcile, settings.Production())
	if got := github.requestsOf(runID); got != 2 {
		t.Fatalf("the pass that lists attempt 2 ended brought the jobs request count to %d, want 2", got)
	}
	requireStoredJob(t, ctx, pool, runID, "release", DeliveryJobConclusionSuccess, "2024-01-01T02:29:00Z")
	requireStoredFinalJobAttempt(t, ctx, pool, runID, 2)

	requireStoredJobsBackfill(t, ctx, reconcile, settings.Production())
	if got := github.requestsOf(runID); got != 2 {
		t.Fatalf("the unchanged pass brought the jobs request count to %d, want it to remain 2", got)
	}
	requireStoredJob(t, ctx, pool, runID, "release", DeliveryJobConclusionSuccess, "2024-01-01T02:29:00Z")
}

// A run listing that names no attempt does not match a stored run with no attempt whose legacy
// listing marked its jobs complete but left no final-listing proof: the import of the run's
// creation window reads the run's latest jobs once and stores them with the proof at attempt 0, and
// the next import of the window reads none.
func TestAnAbsentAttemptDoesNotMatchMissingFinalJobProof(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	const runID = 1002
	github := newStoredJobsGitHub(t)
	reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())
	run := runningCheckRun(runID, 0, "2024-01-01T02:00:00Z")
	run.RunAttempt = nil
	run.CompletedAt = ptrTime("2024-01-01T02:10:00Z")
	conclusion := DeliveryRunConclusionSuccess
	run.Conclusion = &conclusion
	if err := UpsertRun(ctx, pool, run); err != nil {
		t.Fatalf("store the completed run without an attempt: %v", err)
	}
	storeLegacyFinishedBuildListing(t, ctx, pool, runID)
	requireStoredJob(t, ctx, pool, runID, "build", DeliveryJobConclusionSuccess, "2024-01-01T02:05:00Z")
	var storedAttempt, finalAttempt *int
	var complete bool
	if err := pool.QueryRow(ctx, `select run_attempt, jobs_complete, jobs_final_attempt from delivery_runs where repo = 'acme/widgets' and run_id = $1`, runID).Scan(&storedAttempt, &complete, &finalAttempt); err != nil {
		t.Fatalf("read the attempt-less run's job-listing markers: %v", err)
	}
	if storedAttempt != nil || !complete || finalAttempt != nil {
		t.Fatalf("stored run_attempt %v, jobs_complete %v, jobs_final_attempt %v, want null, true, null", storedAttempt, complete, finalAttempt)
	}

	github.list(listedRun(runID, 0, "2024-01-01T02:00:00Z", "2024-01-01T02:10:00Z"))
	github.answerJobs(runID,
		listedJob("build", "2024-01-01T02:00:00Z", "2024-01-01T02:05:00Z", "success"),
		listedJob("release", "2024-01-01T02:06:00Z", "2024-01-01T02:09:00Z", "success"))
	requireStoredJobsBackfill(t, ctx, reconcile, settings.Production())
	if got := github.requestsOf(runID); got != 1 {
		t.Fatalf("the pass without an attempt or final proof made %d jobs requests, want 1", got)
	}
	requireStoredJob(t, ctx, pool, runID, "release", DeliveryJobConclusionSuccess, "2024-01-01T02:09:00Z")
	requireStoredFinalJobAttempt(t, ctx, pool, runID, 0)

	requireStoredJobsBackfill(t, ctx, reconcile, settings.Production())
	if got := github.requestsOf(runID); got != 1 {
		t.Fatalf("the unchanged pass brought the jobs request count to %d, want it to remain 1", got)
	}
	requireStoredJob(t, ctx, pool, runID, "release", DeliveryJobConclusionSuccess, "2024-01-01T02:09:00Z")
}

func TestAFinalJobListingProofAloneLogsNoDeliveryChange(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const runID = 1003
	run := runningCheckRun(runID, 1, "2024-01-01T02:00:00Z")
	run.CompletedAt = ptrTime("2024-01-01T02:10:00Z")
	conclusion := DeliveryRunConclusionSuccess
	run.Conclusion = &conclusion
	if err := UpsertRun(ctx, pool, run); err != nil {
		t.Fatalf("store the completed run: %v", err)
	}
	storeLegacyFinishedBuildListing(t, ctx, pool, runID)
	requireStoredJob(t, ctx, pool, runID, "build", DeliveryJobConclusionSuccess, "2024-01-01T02:05:00Z")
	var complete bool
	var finalAttempt *int
	if err := pool.QueryRow(ctx, `select jobs_complete, jobs_final_attempt from delivery_runs where repo = 'acme/widgets' and run_id = $1`, runID).Scan(&complete, &finalAttempt); err != nil {
		t.Fatalf("read the legacy job-listing markers: %v", err)
	}
	if !complete || finalAttempt != nil {
		t.Fatalf("the legacy write left jobs_complete %v and jobs_final_attempt %v, want true and null", complete, finalAttempt)
	}
	jobs, err := ListRunJobs(ctx, pool, run.Repo, run.RunID)
	if err != nil {
		t.Fatalf("read the stored jobs: %v", err)
	}
	if _, err := pool.Exec(ctx, `update delivery_runs set jobs_complete_attempt = run_attempt where repo = 'acme/widgets' and run_id = $1`, runID); err != nil {
		t.Fatalf("record the attempt of the stored jobs: %v", err)
	}
	before := latestChange(t, ctx, pool)

	if err := UpsertRunJobs(ctx, pool, run.Repo, run.RunID, run.RunAttempt, jobs, ListedAfterEnd(run.RunAttempt)); err != nil {
		t.Fatalf("store the final listing of the same jobs: %v", err)
	}
	requireStoredFinalJobAttempt(t, ctx, pool, runID, 1)
	if changes := changesAfter(t, ctx, pool, before); len(changes) != 0 {
		t.Fatalf("a final-listing proof with unchanged jobs logged %+v, want no delivery changes", changes)
	}
}

func storeLegacyFinishedBuildListing(t *testing.T, ctx context.Context, pool *store.Pool, runID int64) {
	t.Helper()
	previous, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the old replica's jobs write: %v", err)
	}
	defer func() { _ = previous.Rollback(ctx) }()
	if _, err := previous.Exec(ctx, `
		update delivery_runs
		set jobs_unfetchable_at = null, jobs_unfetchable_reason = null, jobs_complete = delivery_runs.jobs_complete or $3
		where repo = $1 and run_id = $2`, "acme/widgets", runID, true); err != nil {
		t.Fatalf("store the old replica's jobs marker: %v", err)
	}
	if _, err := previous.Exec(ctx, `
		insert into delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion, apply_step, apply_step_conclusion)
		select $1, $2, name, $4, $5, 'success', null, null from unnest($3::text[]) as job(name)
		on conflict (repo, run_id, name) do update set
			started_at = excluded.started_at, completed_at = excluded.completed_at, conclusion = excluded.conclusion,
			apply_step = excluded.apply_step, apply_step_conclusion = excluded.apply_step_conclusion
		where delivery_run_jobs.completed_at is null or excluded.completed_at is not null
	`, "acme/widgets", runID, []string{"build"}, ptrTime("2024-01-01T02:00:00Z"), ptrTime("2024-01-01T02:05:00Z")); err != nil {
		t.Fatalf("store the old replica's finished build job: %v", err)
	}
	if err := previous.Commit(ctx); err != nil {
		t.Fatalf("commit the old replica's jobs write: %v", err)
	}
}

func requireStoredFinalJobAttempt(t *testing.T, ctx context.Context, pool *store.Pool, runID int64, want int) {
	t.Helper()
	var got int
	if err := pool.QueryRow(ctx, `select jobs_final_attempt from delivery_runs where repo = 'acme/widgets' and run_id = $1`, runID).Scan(&got); err != nil {
		t.Fatalf("read run %d's final job-listing attempt: %v", runID, err)
	}
	if got != want {
		t.Fatalf("run %d's final job-listing attempt = %d, want %d", runID, got, want)
	}
}
