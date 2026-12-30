package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const attemptRunID = 950

func attemptStart(attempt int) time.Time {
	return time.Date(2026, 12, 1, attempt, 0, 0, 0, time.UTC)
}

func attemptRun(attempt int, ended bool) DeliveryRun {
	run := changeTestRun(attemptRunID, DeliveryRunKindDeploy, attemptStart(1).Add(-time.Minute), attemptStart(attempt))
	run.CreatedAt = new(attemptStart(1))
	run.HeadBranch, run.Event = new("main"), new("push")
	run.RunAttempt = new(attempt)
	if ended {
		run.CompletedAt = new(attemptStart(attempt).Add(10 * time.Minute))
		run.Conclusion = new(DeliveryRunConclusionSuccess)
	}
	return run
}

func attemptJobs(attempt int) []DeliveryRunJob {
	start := attemptStart(attempt)
	conclusion := DeliveryJobConclusionSuccess
	if attempt == 1 {
		conclusion = DeliveryJobConclusionFailure
	}
	return []DeliveryRunJob{
		{Repo: "acme/widgets", RunID: attemptRunID, Name: "build", StartedAt: new(start), CompletedAt: new(start.Add(4 * time.Minute)), Conclusion: new(DeliveryJobConclusionSuccess)},
		{Repo: "acme/widgets", RunID: attemptRunID, Name: "widgets-release / widgets-release", StartedAt: new(start.Add(5 * time.Minute)), CompletedAt: new(start.Add(9 * time.Minute)), Conclusion: &conclusion},
	}
}

// listedAfterEndNaming is a whole listing of a run's jobs read after the run ended whose every job
// names attempt, as GitHub lists them, so it proves and verifies that attempt's final jobs. A nil
// attempt is a listing whose jobs name none.
func listedAfterEndNaming(attempt *int) JobsListing {
	named := 0
	if attempt != nil {
		named = *attempt
	}
	return listedAfterEnd(attempt, true).withJobAttempts([]FetchedJob{{RunAttempt: named}})
}

type attemptGitHub struct {
	*fakeGitHub
	attempt  atomic.Int32
	jobReads atomic.Int32
}

func newAttemptGitHub(t *testing.T, attempt int) *attemptGitHub {
	t.Helper()
	fake := &attemptGitHub{fakeGitHub: newFakeGitHub(t)}
	fake.attempt.Store(int32(attempt))
	run := func() map[string]any {
		attempt := int(fake.attempt.Load())
		run := attemptRun(attempt, true)
		return map[string]any{
			"id": attemptRunID, "run_attempt": attempt, "head_sha": run.HeadSHA, "html_url": run.URL,
			"status": "completed", "conclusion": "success", "head_branch": "main", "event": "push",
			"created_at": run.CreatedAt.Format(time.RFC3339), "run_started_at": run.StartedAt.Format(time.RFC3339),
			"updated_at": run.CompletedAt.Format(time.RFC3339), "head_commit": map[string]any{"timestamp": run.HeadCommitAt.Format(time.RFC3339)},
			"pull_requests": []any{},
		}
	}
	answerGitHub(t, fake.fakeGitHub, map[string]http.HandlerFunc{
		prChecksRunsRoute: func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, map[string]any{"total_count": 1, "workflow_runs": []any{run()}})
		},
		fmt.Sprintf("GET /repos/acme/widgets/actions/runs/%d", attemptRunID): func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, run())
		},
		fmt.Sprintf("GET /repos/acme/widgets/actions/runs/%d/jobs", attemptRunID): func(w http.ResponseWriter, _ *http.Request) {
			fake.jobReads.Add(1)
			listed := []map[string]any{}
			for _, job := range attemptJobs(int(fake.attempt.Load())) {
				listed = append(listed, map[string]any{
					"name": job.Name, "status": "completed", "conclusion": string(*job.Conclusion),
					"started_at": job.StartedAt.Format(time.RFC3339), "completed_at": job.CompletedAt.Format(time.RFC3339),
				})
			}
			mustEncode(t, w, map[string]any{"total_count": len(listed), "jobs": listed})
		},
	})
	return fake
}

func (f *attemptGitHub) pass(ctx context.Context, pool *store.Pool) int32 {
	before := f.jobReads.Load()
	NewReconcile(pool, f.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)
	return f.jobReads.Load() - before
}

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

func TestARerunAfterACompletedAttemptIsReadAgain(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	if err := UpsertRun(ctx, pool, attemptRun(1, true)); err != nil {
		t.Fatalf("store attempt 1: %v", err)
	}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", attemptRunID, new(1), attemptJobs(1), listedAfterEndNaming(new(1))); err != nil {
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

func TestAFinalListingWhoseJobAttemptsWereNotReadDoesNotVerifyTheAttempt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		listing  JobsListing
		verified bool
	}{
		{name: "attempts not read", listing: ListedAfterEnd(new(1)), verified: false},
		{name: "jobs name the attempt", listing: listedAfterEndNaming(new(1)), verified: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			if err := UpsertRun(ctx, pool, attemptRun(1, true)); err != nil {
				t.Fatalf("store attempt 1: %v", err)
			}
			if err := UpsertRunJobs(ctx, pool, "acme/widgets", attemptRunID, new(1), attemptJobs(1), tc.listing); err != nil {
				t.Fatalf("store attempt 1's jobs: %v", err)
			}
			var final *int
			var verified *bool
			if err := pool.QueryRow(ctx, `select jobs_final_attempt, jobs_final_attempt_verified from delivery_runs where repo = 'acme/widgets' and run_id = $1`,
				attemptRunID).Scan(&final, &verified); err != nil {
				t.Fatalf("read the final jobs proof of run %d: %v", attemptRunID, err)
			}
			if final == nil || *final != 1 {
				t.Fatalf("jobs_final_attempt %s; want 1", describeAttempt(final))
			}
			if got := verified != nil && *verified; got != tc.verified {
				t.Fatalf("jobs_final_attempt_verified %t; want %t", got, tc.verified)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAnOldAttemptsReadFinishingAfterTheNewAttemptStartedProvesNothing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	if err := UpsertRun(ctx, pool, attemptRun(1, true)); err != nil {
		t.Fatalf("store attempt 1: %v", err)
	}
	if err := UpsertRun(ctx, pool, attemptRun(2, false)); err != nil {
		t.Fatalf("store attempt 2's start: %v", err)
	}
	err := UpsertRunJobs(ctx, pool, "acme/widgets", attemptRunID, new(1), attemptJobs(1), listedAfterEndNaming(new(1)))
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

	fake := newAttemptGitHub(t, 2)
	if reads := fake.pass(ctx, pool); reads != 1 {
		t.Fatalf("the pass read the run's jobs %d times; want 1", reads)
	}
	if got := storedJobsAttempt(t, ctx, pool); got != 2 {
		t.Fatalf("the run's stored jobs are attempt %d's after the pass; want attempt 2's", got)
	}
	requireJobsProof(t, ctx, pool, new(2), "after the pass")
}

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

func TestAnOlderWritersStaleJobsAfterACompleteProofAreReadAgain(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	if err := UpsertRun(ctx, pool, attemptRun(2, true)); err != nil {
		t.Fatalf("store attempt 2: %v", err)
	}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", attemptRunID, new(2), attemptJobs(2), listedAfterEndNaming(new(2))); err != nil {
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

func TestARunsReadingReplacesNoLaterOne(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	unnumbered, unnumberedRunning := attemptRun(1, true), attemptRun(1, false)
	unnumbered.RunAttempt, unnumberedRunning.RunAttempt = nil, nil
	endedLater := attemptRun(1, true)
	endedLater.CompletedAt = new(attemptStart(1).Add(20 * time.Minute))
	describe := func(run DeliveryRun) string {
		ended := "running"
		if run.CompletedAt != nil {
			ended = "ended " + run.CompletedAt.UTC().Format(time.RFC3339)
		}
		return fmt.Sprintf("attempt %s started %s, %s", describeAttempt(run.RunAttempt), run.StartedAt.UTC().Format(time.RFC3339), ended)
	}
	for i, row := range []struct {
		name         string
		stored, read DeliveryRun
		replaces     bool
	}{
		{"an older attempt", attemptRun(2, true), attemptRun(1, true), false},
		{"an older attempt of a run whose newer one still runs", attemptRun(2, false), attemptRun(1, true), false},
		{"an unfinished reading of a finished attempt", attemptRun(1, true), attemptRun(1, false), false},
		{"a reading with no attempt of a run stored with one", attemptRun(1, true), unnumbered, false},
		{"an unfinished reading of a finished run, neither with an attempt", unnumbered, unnumberedRunning, false},
		{"the end of a running run, neither with an attempt", unnumberedRunning, unnumbered, true},
		{"the end of a running attempt", attemptRun(1, false), attemptRun(1, true), true},
		{"a later end of the same attempt", attemptRun(1, true), endedLater, true},
		{"a new attempt that still runs", attemptRun(1, true), attemptRun(2, false), true},
		{"an attempt of a run stored with none", unnumbered, attemptRun(1, false), true},
	} {
		row.stored.RunID, row.read.RunID = int64(700+i), int64(700+i)
		for _, run := range []DeliveryRun{row.stored, row.read} {
			if err := UpsertRun(ctx, pool, run); err != nil {
				t.Fatalf("%s: store %s: %v", row.name, describe(run), err)
			}
		}
		got, err := ScanRun(pool.QueryRow(ctx, `select `+RunColumns+` from delivery_runs where repo = $1 and run_id = $2`, row.read.Repo, row.read.RunID))
		if err != nil {
			t.Fatalf("%s: read the run: %v", row.name, err)
		}
		want := row.stored
		if row.replaces {
			want = row.read
		}
		if describe(got) != describe(want) {
			t.Errorf("%s: %s read after %s left %s, want %s", row.name, describe(row.read), describe(row.stored), describe(got), describe(want))
		}
	}
}

func TestARedeliveredEventWhoseRunHasANewerAttemptIsTriedAgain(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	ctx = withDeliveryID(ctx, "stored-attempt-1-and-ended-there")
	if err := UpsertRun(ctx, pool, attemptRun(1, true)); err != nil {
		t.Fatalf("store attempt 1: %v", err)
	}
	fake := newAttemptGitHub(t, 2)
	_, err := storeWorkflowDelivery(ctx, fakeIntakeClock(), pool, fake.newTestClient(), settings, DeliveryRunKindDeploy,
		map[string]string{"kind": "workflow", "action": "completed", "run_id": fmt.Sprint(attemptRunID), "run_attempt": "1"})
	if !errors.Is(err, ErrRunAttemptMoved) {
		t.Fatalf("the redelivery of attempt 1's end once GitHub names attempt 2 answered %v, want ErrRunAttemptMoved, which tries it again", err)
	}
}

func TestAReadingOfAnOlderAttemptStoresNoJobs(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		read func(ctx context.Context, pool *store.Pool, fake *attemptGitHub, settings DeliverySettings) error
	}{
		{"the reconcile's listing", func(ctx context.Context, pool *store.Pool, fake *attemptGitHub, _ DeliverySettings) error {
			fake.pass(ctx, pool)
			settings, err := GetSettings(ctx, pool)
			if err == nil && settings.LastError != nil {
				err = errors.New(*settings.LastError)
			}
			return err
		}},
		{"an event's read", func(ctx context.Context, pool *store.Pool, fake *attemptGitHub, settings DeliverySettings) error {
			_, err := storeWorkflowDelivery(ctx, fakeIntakeClock(), pool, fake.newTestClient(), settings, DeliveryRunKindDeploy,
				map[string]string{"kind": "workflow", "action": "completed", "run_id": fmt.Sprint(attemptRunID), "run_attempt": "1"})
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			later := attemptRun(2, true)
			later.HeadSHA = fmt.Sprintf("%040x", attemptRunID)
			if err := UpsertRun(ctx, pool, later); err != nil {
				t.Fatalf("store attempt 2: %v", err)
			}
			if err := UpsertRunJobs(ctx, pool, "acme/widgets", attemptRunID, new(2), attemptJobs(2), ListedWhileRunning()); err != nil {
				t.Fatalf("store attempt 2's jobs: %v", err)
			}
			fake := newAttemptGitHub(t, 1)
			if err := row.read(ctx, pool, fake, settings); err != nil {
				t.Errorf("the reading of attempt 1 failed: %v", err)
			}
			if reads := fake.jobReads.Load(); reads != 0 {
				t.Errorf("the reading of attempt 1 read the run's jobs %d times, want 0", reads)
			}
			if got := storedJobsAttempt(t, ctx, pool); got != 2 {
				t.Errorf("the run's stored jobs are attempt %d's, want attempt 2's", got)
			}
		})
	}
}

func TestAJobReadOfARerunRunStoresItsJobsAsOfTheStoredAttempt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	run := changeTestRun(500, DeliveryRunKindDeploy, started.Add(-time.Minute), started)
	run.RunAttempt = new(2)
	if err := UpsertRun(ctx, pool, run); err != nil {
		t.Fatalf("store run 500 at attempt 2: %v", err)
	}
	fake := newJobsFake(t)
	jobs := newJobIntake(tuningFor(t), intakeTestClient(t), pool, deliveryTestLeases(t, pool), fake.newTestClient(), fakeIntakeClock(), loadedSettingsCache(t, ctx, pool))
	jobs.read(ctx, runKey{repo: "acme/widgets", runID: 500}, settings.Production())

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

// A pull-request-checks delivery that found its run completed and could not list the run's jobs
// still owes them. A repeat of it that GitHub answers with the run unfinished (a lagging answer)
// records nothing that excuses that debt, so the repeat after GitHub answers again reads and
// stores the jobs. Once they are stored, a further repeat reads nothing.
func TestADeliveryThatOwesJobsStillOwesThemAfterARepeatFoundTheRunUnfinished(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	const runID = 952
	var ended, listable atomic.Bool
	var runReads, jobsReads atomic.Int32
	ended.Store(true)
	fake := newFakeGitHub(t)
	fake.handle(fmt.Sprintf("GET /repos/acme/widgets/actions/runs/%d", runID), func(w http.ResponseWriter, _ *http.Request) {
		runReads.Add(1)
		run := map[string]any{
			"id": runID, "run_attempt": 1, "path": ".github/workflows/pr-checks.yml", "event": "push", "head_branch": "topic",
			"head_sha": fmt.Sprintf("%040x", runID), "status": "in_progress",
			"html_url":   fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", runID),
			"created_at": "2026-12-01T01:00:00Z", "run_started_at": "2026-12-01T01:00:00Z", "updated_at": "2026-12-01T01:10:00Z",
		}
		if ended.Load() {
			run["status"], run["conclusion"] = "completed", "success"
		}
		mustEncode(t, w, run)
	})
	fake.handle(fmt.Sprintf("GET /repos/acme/widgets/actions/runs/%d/jobs", runID), func(w http.ResponseWriter, _ *http.Request) {
		jobsReads.Add(1)
		if !listable.Load() {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		mustEncode(t, w, map[string]any{"total_count": 1, "jobs": []map[string]any{{
			"name": "widgets-release / widgets-release", "status": "completed", "conclusion": "success", "run_attempt": 1,
			"started_at": "2026-12-01T01:01:00Z", "completed_at": "2026-12-01T01:10:00Z",
		}}})
	})
	client := fake.newTestClient()
	delivery := withDeliveryID(ctx, "late-in-progress")
	payload := map[string]string{"kind": "workflow", "action": "in_progress", "run_id": fmt.Sprint(runID), "run_attempt": "1"}
	handle := func() error {
		_, err := storeWorkflowDelivery(delivery, fakeIntakeClock(), pool, client, settings, DeliveryRunKindPRChecks, payload)
		return err
	}

	if err := handle(); err == nil || jobsReads.Load() == 0 {
		t.Fatalf("the first handling answered %v after %d jobs reads; want the failed jobs read's error", err, jobsReads.Load())
	}
	ended.Store(false)
	if err := handle(); err != nil {
		t.Fatalf("the repeat that GitHub answered with the run unfinished: %v", err)
	}
	if effects := appliedEffects(t, ctx, pool, "late-in-progress"); effects[effectRunJobs]+effects["run_jobs pr_checks"] != 0 {
		t.Fatalf("after the repeat that found the run unfinished the delivery holds %v; want no %s, since it still owes the jobs", effects, effectRunJobs)
	}
	ended.Store(true)
	listable.Store(true)
	before := jobsReads.Load()
	if err := handle(); err != nil {
		t.Fatalf("the repeat after GitHub recovered: %v", err)
	}
	if got := jobsReads.Load() - before; got != 1 {
		t.Fatalf("the repeat after GitHub recovered read the jobs %d times; want 1", got)
	}
	if jobs, err := ListRunJobs(ctx, pool, "acme/widgets", runID); err != nil || len(jobs) != 1 {
		t.Fatalf("run %d's stored jobs = %+v, %v; want the one listed", runID, jobs, err)
	}
	runs, listings := runReads.Load(), jobsReads.Load()
	if err := handle(); err != nil {
		t.Fatalf("the repeat after the jobs were stored: %v", err)
	}
	if runReads.Load() != runs || jobsReads.Load() != listings {
		t.Fatalf("the repeat after the jobs were stored read the run %d and the jobs %d more times; want none",
			runReads.Load()-runs, jobsReads.Load()-listings)
	}
}

// A replay reads and stores jobs whose completion event was lost. Once the requested attempt has
// terminal jobs, its in-progress and completed deliveries can replay without requesting GitHub.
func TestARepeatedDeployDeliveryWritesTheJobsALostCompletionNeverWrote(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	ids := [2]int{953, 954}
	const lost, final = 0, 1
	var ended atomic.Bool
	var runReads, jobsReads [2]atomic.Int32
	which := func(r *http.Request) int {
		if r.PathValue("run_id") == fmt.Sprint(ids[final]) {
			return final
		}
		return lost
	}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/runs/{run_id}", func(w http.ResponseWriter, r *http.Request) {
		i := which(r)
		runReads[i].Add(1)
		run := map[string]any{
			"id": ids[i], "run_attempt": 1, "path": ".github/workflows/deploy.yml", "event": "push", "head_branch": "main",
			"head_sha": fmt.Sprintf("%040x", ids[i]), "status": "in_progress",
			"html_url":   fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", ids[i]),
			"created_at": "2026-12-01T01:00:00Z", "run_started_at": "2026-12-01T01:00:00Z", "updated_at": "2026-12-01T01:10:00Z",
		}
		if ended.Load() {
			run["status"], run["conclusion"] = "completed", "success"
		}
		mustEncode(t, w, run)
	})
	fake.handle("GET /repos/acme/widgets/actions/runs/{run_id}/jobs", func(w http.ResponseWriter, r *http.Request) {
		jobsReads[which(r)].Add(1)
		mustEncode(t, w, map[string]any{"total_count": 1, "jobs": []map[string]any{{
			"name": "widgets-release / widgets-release", "status": "completed", "conclusion": "success", "run_attempt": 1,
			"started_at": "2026-12-01T01:01:00Z", "completed_at": "2026-12-01T01:10:00Z",
		}}})
	})
	client := fake.newTestClient()
	handle := func(guid string, i int, action string) {
		t.Helper()
		payload := map[string]string{"kind": "workflow", "action": action, "run_id": fmt.Sprint(ids[i]), "run_attempt": "1"}
		if _, err := storeWorkflowDelivery(withDeliveryID(ctx, guid), fakeIntakeClock(), pool, client, settings, DeliveryRunKindDeploy, payload); err != nil {
			t.Fatalf("handle %s of run %d: %v", guid, ids[i], err)
		}
	}
	requests := func() [4]int32 {
		return [4]int32{runReads[lost].Load(), jobsReads[lost].Load(), runReads[final].Load(), jobsReads[final].Load()}
	}

	handle("lost-in-progress", lost, "in_progress")
	handle("final-in-progress", final, "in_progress")
	ended.Store(true)
	handle("final-completed", final, "completed")
	if jobs, err := ListRunJobs(ctx, pool, "acme/widgets", int64(ids[final])); err != nil || len(jobs) != 1 {
		t.Fatalf("control: run %d's completed delivery stored jobs %+v, %v; want the one listed", ids[final], jobs, err)
	}
	if jobs, err := ListRunJobs(ctx, pool, "acme/widgets", int64(ids[lost])); err != nil || len(jobs) != 0 {
		t.Fatalf("control: run %d, whose completed delivery was lost, holds jobs %+v, %v; want none before the repeat", ids[lost], jobs, err)
	}

	before := requests()
	handle("final-in-progress", final, "in_progress")
	if got := requests(); got != before {
		t.Fatalf("the in-progress replay of final run %d made run and jobs reads %v, want no reads beyond %v",
			ids[final], got, before)
	}
	handle("final-completed", final, "completed")
	if after := requests(); after != before {
		t.Fatalf("the completed replay of final run %d made run and jobs reads %v, want no reads beyond %v",
			ids[final], after, before)
	}

	handle("lost-in-progress", lost, "in_progress")
	if got := requests(); got[0]-before[0] != 1 || got[1]-before[1] != 1 {
		t.Fatalf("the repeat of run %d's in-progress delivery read the run %d and the jobs %d times; want each once",
			ids[lost], got[0]-before[0], got[1]-before[1])
	}
	if jobs, err := ListRunJobs(ctx, pool, "acme/widgets", int64(ids[lost])); err != nil || len(jobs) != 1 {
		t.Fatalf("after the repeat, run %d holds jobs %+v, %v; want the one listed", ids[lost], jobs, err)
	}
	if completedWithConclusion(t, ctx, pool, int64(ids[lost])) {
		t.Fatalf("control: the replay completed run %d despite its existing in-progress run receipt", ids[lost])
	}
	before = requests()
	handle("lost-in-progress", lost, "in_progress")
	if after := requests(); after[0]-before[0] != 1 || after[1]-before[1] != 1 {
		t.Fatalf("the repeat with run %d still stored unfinished made requests %v after %v, want one more run read and one more jobs listing",
			ids[lost], after, before)
	}
	handle("lost-completed", lost, "completed")
	if !completedWithConclusion(t, ctx, pool, int64(ids[lost])) {
		t.Fatalf("control: the late completion did not complete run %d", ids[lost])
	}
	before = requests()
	handle("lost-in-progress", lost, "in_progress")
	if after := requests(); after != before {
		t.Fatalf("the repeat after completion of run %d made requests %v after %v, want no more reads", ids[lost], after, before)
	}
}

func TestAParkedDeployDeliveryIsAppliedAfterItsWorkflowMovesToChecks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		repairFirst   bool
		refuseJobs    bool
		legacy        bool
		restoreDeploy bool
		otherProof    bool
		otherChecks   bool
	}{
		{name: "redelivery first"},
		{name: "repair first", repairFirst: true},
		{name: "redelivery first after storing the deploy run", refuseJobs: true},
		{name: "repair first after storing the deploy run", repairFirst: true, refuseJobs: true},
		{name: "repair first after storing a legacy deploy receipt", repairFirst: true, refuseJobs: true, legacy: true},
		{name: "redelivery after restoring the deploy route with a legacy receipt", repairFirst: true, refuseJobs: true, legacy: true, restoreDeploy: true},
		{name: "restore deploy after another delivery proved terminal jobs", repairFirst: true, refuseJobs: true, restoreDeploy: true, otherProof: true},
		{name: "legacy deploy receipt with another delivery's terminal checks jobs", repairFirst: true, refuseJobs: true, legacy: true, otherChecks: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			const id = 955
			var restored atomic.Bool
			var runReads, jobReads atomic.Int32
			fake := newFakeGitHub(t)
			fake.handle(fmt.Sprintf("GET /repos/acme/widgets/actions/runs/%d", id), func(w http.ResponseWriter, _ *http.Request) {
				runReads.Add(1)
				if !restored.Load() && !tc.refuseJobs {
					http.Error(w, "Resource not accessible by integration", http.StatusForbidden)
					return
				}
				run := shippedRun(id)
				run["run_attempt"] = 1
				mustEncode(t, w, run)
			})
			fake.handle(fmt.Sprintf("GET /repos/acme/widgets/actions/runs/%d/jobs", id), func(w http.ResponseWriter, _ *http.Request) {
				jobReads.Add(1)
				if !restored.Load() {
					http.Error(w, "Resource not accessible by integration", http.StatusForbidden)
					return
				}
				listing := shippedRunJobs()
				for _, job := range listing["jobs"].([]map[string]any) {
					job["run_attempt"] = 1
				}
				mustEncode(t, w, listing)
			})
			natsClient := intakeTestClient(t)
			cache := loadedSettingsCache(t, ctx, pool)
			client := fake.newTestClient()
			startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), cache, NewAttributor()))
			awaitBoundDurable(t, natsClient)
			guid := testID(t)
			topic := contracts.GithubWorkflowSubject("acme", "widgets", "deploy.yml", "in_progress")
			payload := map[string]string{
				"kind": "workflow", "repo": deliveryRepo, "path": settings.DeployWorkflowPath,
				"action": "in_progress", "run_id": fmt.Sprint(id), "run_attempt": "1",
			}
			publish := func(guid string) {
				t.Helper()
				publishDelivery(t, natsClient, topic, guid, payload)
				awaitAcknowledged(t, natsClient)
			}
			publish(guid)
			if reads, owed := runReads.Load(), owedCount(t, ctx, pool); reads != 1 || owed != 1 {
				t.Fatalf("control: refused deploy read the run %d times and left %d owed rows, want one each", reads, owed)
			}
			if tc.refuseJobs {
				var kind string
				if err := pool.QueryRow(ctx, `select kind from delivery_runs where repo = $1 and run_id = $2`, deliveryRepo, id).Scan(&kind); err != nil || kind != "deploy" {
					t.Fatalf("control: jobs refusal left run %d with kind %q, %v, want the stored deploy row", id, kind, err)
				}
				if got := jobReplayRow(t, ctx, pool, id, jobReplayProduction); got != "no row" {
					t.Fatalf("control: jobs refusal left a production job [%s]", got)
				}
			}
			if tc.legacy {
				if _, err := pool.Exec(ctx, `update applied_deliveries set effect = 'run' where delivery_id = $1 and effect = 'run deploy'`, guid); err != nil {
					t.Fatalf("store the deploy receipt in its old form: %v", err)
				}
			}
			publish(guid)
			if reads := runReads.Load(); reads != 1 {
				t.Fatalf("control: replay on the parked route read the run %d times total, want only the original read", reads)
			}

			if _, err := pool.Exec(ctx, `update delivery_settings set pr_checks_workflow_path = deploy_workflow_path,
				deploy_workflow_path = '.github/workflows/new-deploy.yml' where singleton`); err != nil || !cache.reload(ctx) {
				t.Fatalf("move the workflow from deploy to checks: %v", err)
			}
			restored.Store(true)
			proveWithOtherDelivery := func(kind DeliveryRunKind) {
				t.Helper()
				other := testID(t)
				publish(other)
				stored, err := storedRunJobs(ctx, pool, deliveryRepo, id)
				if effects := appliedEffects(t, ctx, pool, other); err != nil || stored.kind != kind ||
					stored.attempt != 1 || !stored.final || effects["run_jobs "+string(kind)] != 1 {
					t.Fatalf("control: the other delivery left run %+v, %v, and receipts %v, want final %s attempt 1 with its jobs receipt",
						stored, err, effects, kind)
				}
			}
			if tc.otherChecks {
				proveWithOtherDelivery(DeliveryRunKindPRChecks)
			}
			assertStored := func(after, wantKind string) {
				t.Helper()
				var kind string
				if err := pool.QueryRow(ctx, `select kind from delivery_runs where repo = $1 and run_id = $2`, deliveryRepo, id).Scan(&kind); err != nil || kind != wantKind {
					t.Errorf("after %s, run %d has kind %q, %v, want %s", after, id, kind, err, wantKind)
				}
				if got := jobReplayRow(t, ctx, pool, id, jobReplayProduction); got == "no row" {
					t.Errorf("after %s, run %d has no stored production job", after, id)
				}
				effects := appliedEffects(t, ctx, pool, guid)
				runs := effects["run "+wantKind]
				if wantKind == "deploy" && tc.legacy {
					runs += effects[effectRun]
				}
				wantJobs := 1
				if tc.otherProof {
					wantJobs = 0
				}
				if runs != 1 || effects["run_jobs "+wantKind] != wantJobs {
					t.Errorf("after %s, workflow receipts = %v, want one run and %d jobs receipts for %s", after, effects, wantJobs, wantKind)
				}
			}
			r := NewReconcile(pool, client, events.NewBroker(), NewAttributor())
			var now time.Time
			if err := pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
				t.Fatalf("read the clock for the owed repair: %v", err)
			}
			repair := func() {
				t.Helper()
				if _, err := r.replayOwedDeliveries(ctx, cache.Load(), now, true, nil); err != nil {
					t.Fatalf("repair the owed workflow: %v", err)
				}
			}
			beforeRuns := runReads.Load()
			beforeJobs := jobReads.Load()
			if tc.repairFirst {
				repair()
				var due time.Time
				err := pool.QueryRow(ctx, `select next_attempt_at from delivery_owed_envelopes where delivery_guid = $1`, guid).Scan(&due)
				if reads, jobs := runReads.Load(), jobReads.Load(); reads != beforeRuns || jobs != beforeJobs || err != nil || !due.After(now) {
					t.Errorf("repair before redelivery left %d run reads, %d jobs listings and debt due at %v (%v), want %d, %d, and retained debt deferred past this pass",
						reads, jobs, due, err, beforeRuns, beforeJobs)
				}
				if got := jobReplayRow(t, ctx, pool, id, jobReplayProduction); !tc.otherChecks && got != "no row" {
					t.Errorf("repair before redelivery left the production job [%s], want no row", got)
				}
				if err := expireOwedDeliveries(ctx, pool, now, slog.New(slog.DiscardHandler)); err != nil {
					t.Fatalf("expire ordinary past-window debt: %v", err)
				}
				if owed := owedCount(t, ctx, pool); owed != 1 {
					t.Errorf("after age-out, %d transferred workflow debts remain, want one waiting for redelivery", owed)
				}
			}
			wantKind := "pr_checks"
			if tc.restoreDeploy {
				if _, err := pool.Exec(ctx, `update delivery_settings set deploy_workflow_path = $1,
					pr_checks_workflow_path = $2 where singleton`, settings.DeployWorkflowPath, settings.PRChecksWorkflowPath); err != nil || !cache.reload(ctx) {
					t.Fatalf("restore the deploy route: %v", err)
				}
				wantKind = "deploy"
				wantRuns, wantJobs := beforeRuns, beforeJobs
				if tc.otherProof {
					proveWithOtherDelivery(DeliveryRunKindDeploy)
					wantRuns, wantJobs = beforeRuns+1, beforeJobs+1
					if effects := appliedEffects(t, ctx, pool, guid); effects["run deploy"] != 1 || effects["run_jobs deploy"] != 0 {
						t.Fatalf("control: the parked delivery has receipts %v, want its original run receipt only", effects)
					}
				}
				if err := pool.QueryRow(ctx, `select next_attempt_at from delivery_owed_envelopes where delivery_guid = $1`, guid).Scan(&now); err != nil {
					t.Fatalf("read the deferred workflow's repair time: %v", err)
				}
				repair()
				if reads, jobs, owed := runReads.Load(), jobReads.Load(), owedCount(t, ctx, pool); reads != wantRuns || jobs != wantJobs || owed != 1 {
					t.Errorf("repair with deploy restored left %d run reads, %d job listings and %d debts, want %d, %d and 1",
						reads, jobs, owed, wantRuns, wantJobs)
				}
			}
			publish(guid)
			assertStored("redelivery", wantKind)
			if owed := owedCount(t, ctx, pool); owed != 0 {
				t.Errorf("after redelivery, %d owed rows remain, want none", owed)
			}
			if !tc.repairFirst {
				oweEnvelope(t, ctx, pool, guid, topic, replayPayload(t, payload), "")
				if err := pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
					t.Fatalf("read the clock after restoring the debt: %v", err)
				}
				repair()
				if owed := owedCount(t, ctx, pool); owed != 0 {
					t.Errorf("repair with durable checks proof left %d owed rows, want none", owed)
				}
			}
			wantRunReads, wantJobReads := int32(2), int32(1)
			if tc.otherChecks {
				wantRunReads++
				wantJobReads++
			}
			if tc.refuseJobs {
				wantJobReads++
			}
			if runs, jobs := runReads.Load(), jobReads.Load(); runs != wantRunReads || jobs != wantJobReads {
				t.Errorf("initial delivery, redelivery and repair read the run %d times and listed jobs %d times, want %d and %d",
					runs, jobs, wantRunReads, wantJobReads)
			}
		})
	}
}
