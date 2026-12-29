package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The tests of this file replay deliveries of a run whose stored jobs are final for the attempt the
// store holds, after GitHub re-ran the run and Dispatch heard nothing of the new attempt, and hold
// the replay to what main does. No stored proof can show that GitHub holds no later attempt, so a
// replay reads wherever main's replay can write. The file uses only what main holds (and
// replay_cost_job_events_test.go), so each test passes at main.

const (
	rerunJobEvent       = 990
	rerunBurst          = 991
	rerunDeployDelivery = 992
	rerunChecksDelivery = 993
	rerunNoRowDelivery  = 994
	rerunRetried        = 995
)

// rerunStart and rerunEnd are when attempt of a test run starts and ends: attempt 1 in the first
// ten minutes of the hour, attempt 2 an hour later.
func rerunStart(attempt int) time.Time { return jobReplayAt(60 * (attempt - 1)) }

func rerunEnd(attempt int) time.Time { return rerunStart(attempt).Add(10 * time.Minute) }

// rerunFailedProduction and rerunPassedProduction are the production job of attempt 1, failed, and
// of attempt 2, passed, as GitHub lists them.
func rerunFailedProduction() map[string]any {
	return jobReplayListed(jobReplayProduction, rerunStart(1).Add(time.Minute), new(rerunStart(1).Add(9*time.Minute)), DeliveryJobConclusionFailure)
}

func rerunPassedProduction() map[string]any {
	return jobReplayListed(jobReplayProduction, rerunStart(2).Add(time.Minute), new(rerunStart(2).Add(9*time.Minute)), DeliveryJobConclusionSuccess)
}

// rerunStillRunning is a smoke job of attempt 2 that still runs, which keeps attempt 2 running.
func rerunStillRunning() map[string]any {
	return jobReplayListed("smoke", rerunStart(2).Add(2*time.Minute), nil, "")
}

func describeRerunFailed() string {
	return describeJobReplay(new(rerunStart(1).Add(time.Minute)), new(rerunStart(1).Add(9*time.Minute)), new(DeliveryJobConclusionFailure))
}

func describeRerunPassed() string {
	return describeJobReplay(new(rerunStart(2).Add(time.Minute)), new(rerunStart(2).Add(9*time.Minute)), new(DeliveryJobConclusionSuccess))
}

// rerunStoreFinal stores attempt 1 of deploy run id completed with its production job failed, a
// whole listing made after the attempt ended (the proof UpsertRunJobs writes for final jobs), as
// the attempt's completed delivery stores it.
func rerunStoreFinal(t *testing.T, ctx context.Context, pool *store.Pool, id int64) {
	t.Helper()
	run := jobReplayRunning(id, 1, rerunStart(1))
	run.CompletedAt, run.Conclusion = new(rerunEnd(1)), new(DeliveryRunConclusionFailure)
	jobReplayTrack(t, ctx, pool, run)
	if err := UpsertRunJobs(ctx, pool, deliveryRepo, id, run.RunAttempt, []DeliveryRunJob{{
		Repo: deliveryRepo, RunID: id, Name: jobReplayProduction, StartedAt: new(rerunStart(1).Add(time.Minute)),
		CompletedAt: new(rerunStart(1).Add(9 * time.Minute)), Conclusion: new(DeliveryJobConclusionFailure),
	}}, ListedAfterEnd(run.RunAttempt)); err != nil {
		t.Fatalf("store the final jobs of attempt 1 of run %d: %v", id, err)
	}
	if got, want := rerunStored(t, ctx, pool, id), "attempt 1, completed true, final jobs true"; got != want {
		t.Fatalf("control: run %d holds %s; want %s", id, got, want)
	}
}

// rerunStored describes what the store holds of run id: its attempt, whether it is completed, and
// whether its jobs hold the final proof for that attempt (jobs_final_attempt and jobs_final_digest,
// as UpsertRunJobs writes them for a whole listing made after the attempt ended).
func rerunStored(t *testing.T, ctx context.Context, pool *store.Pool, id int64) string {
	t.Helper()
	var attempt int
	var completed, final bool
	err := pool.QueryRow(ctx, `select coalesce(run_attempt, 0), completed_at is not null,
		coalesce(jobs_final_attempt = coalesce(run_attempt, 0) and jobs_final_digest is not null, false)
		from delivery_runs where repo = $1 and run_id = $2`, deliveryRepo, id).Scan(&attempt, &completed, &final)
	if errors.Is(err, pgx.ErrNoRows) {
		return "no row"
	}
	if err != nil {
		t.Fatalf("read run %d: %v", id, err)
	}
	return fmt.Sprintf("attempt %d, completed %t, final jobs %t", attempt, completed, final)
}

// Attempt 1 of a tracked deploy run completed, and its jobs are final for attempt 1: a whole
// listing made after the attempt ended stored its production job failed. GitHub then re-runs the
// run, and Dispatch hears nothing of attempt 2 before a take-over: attempt 2's production job
// passes while smoke still runs. A replay of attempt 1's production-job event, whose job started
// before attempt 1 completed, lists the run's jobs once, as main does, and stores the passing
// production job: GitHub lists the latest attempt's jobs, and the store, which still holds attempt
// 1, takes them under it. The deploy recording and the shipping query read that row.
//
// A release that skips a job event whose job started before the stored attempt completed, while
// that attempt's jobs are final, fails it: the replay lists nothing, and the production job stays
// failed.
func TestAJobEventReplayedAfterARerunOnlyGitHubKnowsStoresTheNewAttemptsJob(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	const id = rerunJobEvent
	rerunStoreFinal(t, ctx, pool, id)
	fake := newJobReplayFake(t, id, rerunPassedProduction(), rerunStillRunning())
	failedStart, failedEnd := rerunStart(1).Add(time.Minute), rerunStart(1).Add(9*time.Minute)
	event := jobReplayCompleted(t, "attempt-1-production-failed", id, jobReplayProduction, &failedStart, failedEnd, DeliveryJobConclusionFailure)

	armed, listings := fake.receive(t, ctx, pool, event)
	if got, want := jobReplayRow(t, ctx, pool, id, jobReplayProduction), describeRerunPassed(); armed != 1 || listings != 1 || got != want {
		t.Fatalf("the replay of attempt 1's production-job event, after a re-run only GitHub knows passed the production job, armed %d reads, made %d listings and left the production job [%s]; want one listing and attempt 2's passing job [%s]",
			armed, listings, got, want)
	}
}

// Three job events of one tracked deploy run whose stored jobs are final reach a new holder within
// one burst: at 0, at three quarters of jobQuiet and at one and a quarter jobQuiet. The first and
// the third carry no start, the second a start before the run completed. Main schedules a read for
// each, each moving the burst's timer, so the three cost one listing of the run's jobs, jobQuiet
// after the third.
//
// A release that skips the second event fails it: the first event's timer fires jobQuiet after it,
// before the third arrives, and the third arms a second listing.
func TestJobEventsOfAFinalRunInOneBurstCostOneListingAsMains(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	const id = rerunBurst
	rerunStoreFinal(t, ctx, pool, id)
	fake := newJobReplayFake(t, id, rerunFailedProduction())
	failedStart, failedEnd := rerunStart(1).Add(time.Minute), rerunStart(1).Add(9*time.Minute)
	events := []jobReplayEvent{
		jobReplayCompleted(t, "burst-first-no-start", id, "build", nil, rerunStart(1).Add(2*time.Minute), DeliveryJobConclusionSuccess),
		jobReplayCompleted(t, "burst-second-started", id, jobReplayProduction, &failedStart, failedEnd, DeliveryJobConclusionFailure),
		jobReplayCompleted(t, "burst-third-no-start", id, "post-release", nil, rerunStart(1).Add(10*time.Minute), DeliveryJobConclusionSuccess),
	}

	before := fake.listings.Load()
	clock := fakeIntakeClock()
	holder := newJobIntake(tuningFor(t), nil, pool, nil, fake.client, clock, loadedSettingsCache(t, ctx, pool))
	for i, gap := range []time.Duration{0, jobQuiet * 3 / 4, jobQuiet / 2} {
		clock.Advance(gap)
		holder.receive(withDeliveryID(ctx, events[i].delivery), events[i].payload)
	}
	clock.Advance(jobMaxWait)
	if listings := fake.listings.Load() - before; listings != 1 {
		t.Fatalf("three job events of run %d at 0, %s and %s made %d listings of its jobs; want 1, as main, whose every event moves the burst's timer",
			id, jobQuiet*3/4, jobQuiet*5/4, listings)
	}
}

// rerunRun is a fake GitHub of one workflow run that GitHub re-runs: it answers the run at the
// attempt set last, running or, once ended is set, completed with failure, or 404 while missing is
// set, as GitHub can answer a run it has just created. It answers the run's jobs as set last
// (jobReplayFake.list), and counts its reads of the run.
type rerunRun struct {
	*jobReplayFake
	id             int64
	kind           DeliveryRunKind
	attempt        atomic.Int32
	ended, missing atomic.Bool
	runReads       atomic.Int32
}

func newRerunRun(t *testing.T, id int64, kind DeliveryRunKind, jobs ...map[string]any) *rerunRun {
	t.Helper()
	f := &rerunRun{jobReplayFake: newJobReplayFake(t, id, jobs...), id: id, kind: kind}
	f.attempt.Store(1)
	f.handle(fmt.Sprintf("GET /repos/acme/widgets/actions/runs/%d", id), func(w http.ResponseWriter, _ *http.Request) {
		f.runReads.Add(1)
		if f.missing.Load() {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			return
		}
		mustEncode(t, w, f.answer())
	})
	return f
}

// answer is GitHub's answer of the run as it stands: a deploy run of a push to main, or a
// pull-request checks run of a pull request's branch.
func (f *rerunRun) answer() map[string]any {
	attempt := int(f.attempt.Load())
	workflow, branch, event := ".github/workflows/deploy.yml", "main", "push"
	if f.kind == DeliveryRunKindPRChecks {
		workflow, branch, event = ".github/workflows/pr-checks.yml", "topic", "pull_request"
	}
	run := map[string]any{
		"id": f.id, "run_attempt": attempt, "path": workflow, "event": event, "head_branch": branch,
		"head_sha": fmt.Sprintf("%040x", f.id), "html_url": fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", f.id),
		"status": "in_progress", "created_at": rerunStart(1).Format(time.RFC3339),
		"run_started_at": rerunStart(attempt).Format(time.RFC3339), "updated_at": rerunStart(attempt).Add(time.Minute).Format(time.RFC3339),
		"head_commit":   map[string]any{"timestamp": rerunStart(1).Add(-time.Minute).Format(time.RFC3339)},
		"pull_requests": []any{},
	}
	if f.ended.Load() {
		run["status"], run["conclusion"], run["updated_at"] = "completed", "failure", rerunEnd(attempt).Format(time.RFC3339)
	}
	return run
}

// deliver handles the run's workflow delivery guid, of action and attempt, under settings
// (storeWorkflowDelivery), and answers its error.
func (f *rerunRun) deliver(ctx context.Context, pool *store.Pool, settings DeliverySettings, guid, action string, attempt int) error {
	payload := map[string]string{"kind": "workflow", "action": action, "run_id": fmt.Sprint(f.id), "run_attempt": fmt.Sprint(attempt)}
	_, err := storeWorkflowDelivery(withDeliveryID(ctx, guid), fakeIntakeClock(), pool, f.client, settings, f.kind, payload)
	return err
}

// Attempt 1 of a deploy run, and of a pull-request checks run: its in-progress delivery stores the
// run's row, and its completed delivery stores the run completed with its production job failed,
// a whole listing made after the attempt ended. GitHub then re-runs the run, and Dispatch hears
// nothing of attempt 2 before a take-over: attempt 2's production job passes while smoke still
// runs. A replay of each of attempt 1's deliveries stores what main's replay stores, which is
// nothing: main reads the run, GitHub answers attempt 2 running, UpsertRun writes no row for a
// delivery that holds its run receipt (effectRun), and a running run's jobs are not read. The run
// keeps attempt 1 completed with its failed production job; the replay of the run's job events
// stores attempt 2's jobs (TestAJobEventReplayedAfterARerunOnlyGitHubKnowsStoresTheNewAttemptsJob).
// A new delivery of attempt 2 then stores attempt 2 running: the control that the store takes
// GitHub's answer of the re-run when a delivery writes it.
func TestAReplayedWorkflowDeliveryOfAnAttemptGitHubRerunStoresWhatMainsStores(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		id   int64
		kind DeliveryRunKind
	}{
		{"deploy", rerunDeployDelivery, DeliveryRunKindDeploy},
		{"checks", rerunChecksDelivery, DeliveryRunKindPRChecks},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			fake := newRerunRun(t, c.id, c.kind, rerunFailedProduction())
			if err := fake.deliver(ctx, pool, settings, "attempt-1-in-progress", "in_progress", 1); err != nil {
				t.Fatalf("handle attempt 1's in-progress delivery: %v", err)
			}
			fake.ended.Store(true)
			if err := fake.deliver(ctx, pool, settings, "attempt-1-completed", "completed", 1); err != nil {
				t.Fatalf("handle attempt 1's completed delivery: %v", err)
			}
			stored, production := rerunStored(t, ctx, pool, c.id), jobReplayRow(t, ctx, pool, c.id, jobReplayProduction)
			if want := "attempt 1, completed true, final jobs true"; stored != want || production != describeRerunFailed() {
				t.Fatalf("control: attempt 1's deliveries left run %d with %s and the production job [%s]; want %s and the failure [%s]",
					c.id, stored, production, want, describeRerunFailed())
			}

			fake.attempt.Store(2)
			fake.ended.Store(false)
			fake.list(rerunPassedProduction(), rerunStillRunning())
			for _, d := range []struct{ guid, action string }{{"attempt-1-in-progress", "in_progress"}, {"attempt-1-completed", "completed"}} {
				if err := fake.deliver(ctx, pool, settings, d.guid, d.action, 1); err != nil {
					t.Fatalf("replay %s after the re-run: %v", d.guid, err)
				}
			}
			stored, production = rerunStored(t, ctx, pool, c.id), jobReplayRow(t, ctx, pool, c.id, jobReplayProduction)
			if want := "attempt 1, completed true, final jobs true"; stored != want || production != describeRerunFailed() {
				t.Fatalf("the replay of attempt 1's deliveries, after a re-run only GitHub knows, left run %d with %s and the production job [%s]; want what main's replay leaves, %s and the failure [%s]",
					c.id, stored, production, want, describeRerunFailed())
			}

			if err := fake.deliver(ctx, pool, settings, "attempt-2-in-progress", "in_progress", 2); err != nil {
				t.Fatalf("handle attempt 2's in-progress delivery: %v", err)
			}
			if got, want := rerunStored(t, ctx, pool, c.id), "attempt 2, completed false, final jobs false"; got != want {
				t.Fatalf("control: attempt 2's in-progress delivery left run %d with %s; want %s", c.id, got, want)
			}
		})
	}
}

// A pull-request checks run's in-progress delivery finds no run at GitHub: GitHub answers 404, as it
// can for a run it has just created. The intake logs the error and acknowledges the delivery, which
// wrote no row and holds no run receipt (effectRun). The run's completed delivery then stores
// attempt 1 completed with its final jobs. GitHub re-runs the run, and Dispatch hears nothing of
// attempt 2 before a take-over. A replay of the in-progress delivery reads the run once, as main's
// does, and stores attempt 2 running: UpsertRun writes the row for a delivery that holds no run
// receipt, and the pull-request checks readers read that row.
//
// A release that skips a delivery while the store holds final jobs for its attempt, whether or not
// the delivery wrote its run's row, fails it: the replay reads nothing, and the run stays attempt
// 1 completed.
func TestAReplayedChecksDeliveryThatWroteNoRowStoresTheAttemptGitHubRerun(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	const id = rerunNoRowDelivery
	fake := newRerunRun(t, id, DeliveryRunKindPRChecks, rerunFailedProduction())
	fake.missing.Store(true)
	if err := fake.deliver(ctx, pool, settings, "checks-in-progress-not-found", "in_progress", 1); !errors.Is(err, ErrRunNotFound) {
		t.Fatalf("control: the in-progress delivery GitHub answered 404 returned %v; want %v", err, ErrRunNotFound)
	}
	if got := rerunStored(t, ctx, pool, id); got != "no row" {
		t.Fatalf("control: after the 404 the store holds run %d with %s; want no row", id, got)
	}

	fake.missing.Store(false)
	fake.ended.Store(true)
	if err := fake.deliver(ctx, pool, settings, "checks-completed", "completed", 1); err != nil {
		t.Fatalf("handle attempt 1's completed delivery: %v", err)
	}
	if got, want := rerunStored(t, ctx, pool, id), "attempt 1, completed true, final jobs true"; got != want {
		t.Fatalf("control: attempt 1's completed delivery left run %d with %s; want %s", id, got, want)
	}

	fake.attempt.Store(2)
	fake.ended.Store(false)
	fake.list(rerunPassedProduction(), rerunStillRunning())
	reads := fake.runReads.Load()
	if err := fake.deliver(ctx, pool, settings, "checks-in-progress-not-found", "in_progress", 1); err != nil {
		t.Fatalf("replay the in-progress delivery after the re-run: %v", err)
	}
	if got, want, read := rerunStored(t, ctx, pool, id), "attempt 2, completed false, final jobs false", fake.runReads.Load()-reads; got != want || read != 1 {
		t.Fatalf("the replay of the in-progress delivery that wrote no row, after a re-run only GitHub knows, read the run %d times and left run %d with %s; want one read, as main's, and %s",
			read, id, got, want)
	}
}

// Attempt 1 of a deploy run: its in-progress delivery stores the run's row and holds its run
// receipt only (GitHub answered the run running), and its completed delivery stores the run
// completed with its production job failed, a whole listing made after the attempt ended. GitHub
// then re-runs the run, and attempt 2 completes with its production job passed before a take-over,
// while Dispatch still stores attempt 1. The replay of the in-progress delivery reads the run, as
// main's does: GitHub answers attempt 2 completed, UpsertRun writes no row for a delivery that
// holds its run receipt, and UpsertRunJobs refuses attempt 2's listing under the stored attempt 1
// (ErrRunAttemptMoved), an error the intake retries (timelineRetry), so the delivery stays owed.
// Attempt 2's completed delivery then stores attempt 2's row, and its jobs listing answers a
// temporary 404 (ErrRunNotFound), which the intake acknowledges. Once GitHub lists the jobs again,
// the retry of the in-progress delivery writes attempt 2's passing production job under the stored
// attempt 2. The deploy recording and the shipping query read that row.
//
// A release that acknowledges the in-progress delivery on attempt 1's final jobs fails it: the
// intake owes no retry, and the production job stays failed.
func TestARetriedDeployDeliveryWritesTheJobsOfAnAttemptGitHubRerunAndCompleted(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	const id = rerunRetried
	fake := newRerunRun(t, id, DeliveryRunKindDeploy, rerunFailedProduction())
	if err := fake.deliver(ctx, pool, settings, "attempt-1-in-progress", "in_progress", 1); err != nil {
		t.Fatalf("handle attempt 1's in-progress delivery: %v", err)
	}
	fake.ended.Store(true)
	if err := fake.deliver(ctx, pool, settings, "attempt-1-completed", "completed", 1); err != nil {
		t.Fatalf("handle attempt 1's completed delivery: %v", err)
	}
	stored, production := rerunStored(t, ctx, pool, id), jobReplayRow(t, ctx, pool, id, jobReplayProduction)
	if want := "attempt 1, completed true, final jobs true"; stored != want || production != describeRerunFailed() {
		t.Fatalf("control: attempt 1's deliveries left run %d with %s and the production job [%s]; want %s and the failure [%s]",
			id, stored, production, want, describeRerunFailed())
	}

	fake.attempt.Store(2)
	fake.list(rerunPassedProduction())
	beforeReplay := fake.runReads.Load()
	replayErr := fake.deliver(ctx, pool, settings, "attempt-1-in-progress", "in_progress", 1)
	owed := timelineRetry(replayErr) != nil
	if reads := fake.runReads.Load() - beforeReplay; reads != 1 || !errors.Is(replayErr, ErrRunAttemptMoved) || !owed {
		t.Fatalf("the older in-progress delivery read the run %d times and returned %v (retry owed: %t); want one run read and a retry for the unstored attempt",
			reads, replayErr, owed)
	}

	fake.listing.Store(nil)
	if err := fake.deliver(ctx, pool, settings, "attempt-2-completed", "completed", 2); !errors.Is(err, ErrRunNotFound) {
		t.Fatalf("control: attempt 2's completed delivery, whose jobs listing GitHub answered 404, returned %v; want %v, which the intake acknowledges", err, ErrRunNotFound)
	}
	if got, want := rerunStored(t, ctx, pool, id), "attempt 2, completed true, final jobs false"; got != want {
		t.Fatalf("control: attempt 2's completed delivery left run %d with %s; want %s", id, got, want)
	}

	fake.list(rerunPassedProduction())
	if owed {
		if err := fake.deliver(ctx, pool, settings, "attempt-1-in-progress", "in_progress", 1); err != nil {
			t.Fatalf("retry the in-progress delivery the intake owed: %v", err)
		}
	}
	if got, want := jobReplayRow(t, ctx, pool, id, jobReplayProduction), describeRerunPassed(); got != want {
		t.Fatalf("after a re-run only GitHub knew completed, the replay of attempt 1's in-progress delivery answered %v (owed a retry: %t), and attempt 2's own jobs listing answered 404, the production job is [%s]; want attempt 2's passing job [%s], which main's retry writes",
			replayErr, owed, got, want)
	}
}
