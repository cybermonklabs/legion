package delivery

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// The tests of this file hold writes of a run's jobs that a repeat of a delivery makes (a
// take-over's replay of the stream, or GitHub's redelivery), as main's repeat makes them, and that
// a check of the store which reads nothing from GitHub (storeWorkflowDelivery, JobIntake.receive)
// must not skip. The production deploy recording and the shipping query read a deploy run's jobs,
// and the pull-request checks readers the jobs of a completed checks run.

const (
	lostWriteLaterAttempt = 955
	lostWriteApplyChange  = 956
	lostWriteJobEvent     = 957
	lostWriteReconciled   = 958
	lostWriteStaleAnswer  = 965
)

const lostWriteApplyStep = "Run ./.github/actions/apply"

func lostWriteStart(attempt int) time.Time {
	return time.Date(2026, 12, 2, attempt, 0, 0, 0, time.UTC)
}

func lostWriteEnd(attempt int) time.Time { return lostWriteStart(attempt).Add(10 * time.Minute) }

// lostWriteStored is attempt of run id as StoredRun stores GitHub's answer of it (lostWriteRun):
// a deploy run of a push to main, or a pull-request checks run of a pull request's branch,
// completed with success when ended.
func lostWriteStored(id int64, kind DeliveryRunKind, attempt int, ended bool) DeliveryRun {
	branch, event := "main", "push"
	if kind == DeliveryRunKindPRChecks {
		branch, event = "topic", "pull_request"
	}
	created := lostWriteStart(1)
	run := DeliveryRun{
		Repo: deliveryRepo, RunID: id, RunAttempt: new(attempt), Kind: kind, HeadSHA: fmt.Sprintf("%040x", id),
		HeadCommitAt: created.Add(-time.Minute), StartedAt: lostWriteStart(attempt), CreatedAt: &created,
		URL: fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", id), HeadBranch: &branch, Event: &event,
	}
	if ended {
		run.CompletedAt, run.Conclusion = new(lostWriteEnd(attempt)), new(DeliveryRunConclusionSuccess)
	}
	return run
}

// lostWriteJob is the production job of attempt of run id as RunJobs stores GitHub's answer of it
// (lostWriteRun), under production settings whose apply step is applyStep (nil: none set).
func lostWriteJob(id int64, attempt int, applyStep *string) DeliveryRunJob {
	start := lostWriteStart(attempt)
	job := DeliveryRunJob{
		Repo: deliveryRepo, RunID: id, Name: "widgets-release / widgets-release",
		StartedAt: new(start.Add(time.Minute)), CompletedAt: new(start.Add(9 * time.Minute)),
		Conclusion: new(DeliveryJobConclusionSuccess),
	}
	if applyStep != nil {
		job.ApplyStep, job.ApplyStepConclusion = applyStep, new(DeliveryJobConclusionSuccess)
	}
	return job
}

// lostWriteReads is what one handling asked of the fake GitHub: its reads of the run and of the
// run's jobs, and every request it made, token mints and installation reads included.
type lostWriteReads struct{ run, jobs, all int32 }

func (r lostWriteReads) String() string {
	return fmt.Sprintf("%d read(s) of the run and %d of its jobs, %d request(s) in all", r.run, r.jobs, r.all)
}

// lostWriteRun is a fake GitHub of one workflow run: it answers the run at attempt, in progress
// until ended is set and then completed with success, and the run's jobs, the production job of
// attempt (lostWriteJob) with its apply step succeeded, or 404 while unlisted is set, as GitHub
// answers a listing of a run whose jobs it cannot find. It counts its reads of the run and of the
// run's jobs, and every request.
type lostWriteRun struct {
	*fakeGitHub
	client                        *githubapp.Client
	id                            int64
	kind                          DeliveryRunKind
	attempt                       atomic.Int32
	ended, unlisted               atomic.Bool
	runReads, jobsReads, requests atomic.Int32
}

func newLostWriteRun(t *testing.T, id int64, kind DeliveryRunKind) *lostWriteRun {
	t.Helper()
	f := &lostWriteRun{fakeGitHub: newFakeGitHub(t), id: id, kind: kind}
	f.attempt.Store(1)
	f.handle(fmt.Sprintf("GET /repos/acme/widgets/actions/runs/%d", id), func(w http.ResponseWriter, _ *http.Request) {
		f.runReads.Add(1)
		mustEncode(t, w, f.answer())
	})
	f.handle(fmt.Sprintf("GET /repos/acme/widgets/actions/runs/%d/jobs", id), func(w http.ResponseWriter, _ *http.Request) {
		f.jobsReads.Add(1)
		if f.unlisted.Load() {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			return
		}
		job := lostWriteJob(id, int(f.attempt.Load()), nil)
		mustEncode(t, w, map[string]any{"total_count": 1, "jobs": []map[string]any{{
			"name": job.Name, "status": "completed", "conclusion": string(*job.Conclusion),
			"started_at": job.StartedAt.Format(time.RFC3339), "completed_at": job.CompletedAt.Format(time.RFC3339),
			"steps": []map[string]any{{"name": lostWriteApplyStep, "status": "completed", "conclusion": "success"}},
		}}})
	})
	f.client = newAppClient(t, githubtest.Spec{Record: func(*http.Request) { f.requests.Add(1) }, Handle: f.mux.ServeHTTP})
	return f
}

// answer is GitHub's answer of the run as it stands, which StoredRun stores as lostWriteStored.
func (f *lostWriteRun) answer() map[string]any {
	attempt, ended := int(f.attempt.Load()), f.ended.Load()
	stored := lostWriteStored(f.id, f.kind, attempt, ended)
	workflow := ".github/workflows/deploy.yml"
	if f.kind == DeliveryRunKindPRChecks {
		workflow = ".github/workflows/pr-checks.yml"
	}
	run := map[string]any{
		"id": f.id, "run_attempt": attempt, "path": workflow, "event": *stored.Event, "head_branch": *stored.HeadBranch,
		"head_sha": stored.HeadSHA, "html_url": stored.URL, "status": "in_progress",
		"created_at": stored.CreatedAt.Format(time.RFC3339), "run_started_at": stored.StartedAt.Format(time.RFC3339),
		"updated_at":    stored.StartedAt.Add(time.Minute).Format(time.RFC3339),
		"head_commit":   map[string]any{"timestamp": stored.HeadCommitAt.Format(time.RFC3339)},
		"pull_requests": []any{},
	}
	if ended {
		run["status"], run["conclusion"], run["updated_at"] = "completed", "success", stored.CompletedAt.Format(time.RFC3339)
	}
	return run
}

func (f *lostWriteRun) reads() lostWriteReads {
	return lostWriteReads{run: f.runReads.Load(), jobs: f.jobsReads.Load(), all: f.requests.Load()}
}

// since is what the fake was asked after before.
func (f *lostWriteRun) since(before lostWriteReads) lostWriteReads {
	now := f.reads()
	return lostWriteReads{run: now.run - before.run, jobs: now.jobs - before.jobs, all: now.all - before.all}
}

// deliver handles the run's workflow delivery guid, of action and attempt, under settings
// (storeWorkflowDelivery), and answers what it asked of GitHub.
func (f *lostWriteRun) deliver(t *testing.T, ctx context.Context, pool *store.Pool, settings DeliverySettings, guid, action string, attempt int) lostWriteReads {
	t.Helper()
	before := f.reads()
	payload := map[string]string{"kind": "workflow", "action": action, "run_id": fmt.Sprint(f.id), "run_attempt": fmt.Sprint(attempt)}
	if _, err := storeWorkflowDelivery(withDeliveryID(ctx, guid), fakeIntakeClock(), pool, f.client, settings, f.kind, payload); err != nil {
		t.Fatalf("handle delivery %s of run %d: %v", guid, f.id, err)
	}
	return f.since(before)
}

// storeFinalAttempt stores attempt of run id completed with its final jobs, as the run's
// completed delivery writes them: the run (UpsertRun), then a whole listing of its jobs made after
// the attempt ended (UpsertRunJobs), under production settings with no apply step.
func storeFinalAttempt(t *testing.T, ctx context.Context, pool *store.Pool, id int64, kind DeliveryRunKind, attempt int) {
	t.Helper()
	run := lostWriteStored(id, kind, attempt, true)
	if err := UpsertRun(ctx, pool, run); err != nil {
		t.Fatalf("store attempt %d of run %d completed: %v", attempt, id, err)
	}
	if err := UpsertRunJobs(ctx, pool, deliveryRepo, id, run.RunAttempt, []DeliveryRunJob{lostWriteJob(id, attempt, nil)}, ListedAfterEnd(run.RunAttempt)); err != nil {
		t.Fatalf("store the final jobs of attempt %d of run %d: %v", attempt, id, err)
	}
	if stored, err := storedRunJobs(ctx, pool, deliveryRepo, id); err != nil || stored.attempt != attempt || !stored.final {
		t.Fatalf("control: run %d holds attempt %d, final %t (%v); want attempt %d with its final jobs", id, stored.attempt, stored.final, err, attempt)
	}
}

// lostWriteJobs describes the jobs the store holds of run id (describeLostWriteJob), "" for none.
func lostWriteJobs(t *testing.T, ctx context.Context, pool *store.Pool, id int64) string {
	t.Helper()
	jobs, err := ListRunJobs(ctx, pool, deliveryRepo, id)
	if err != nil {
		t.Fatalf("list the stored jobs of run %d: %v", id, err)
	}
	described := make([]string, 0, len(jobs))
	for _, job := range jobs {
		described = append(described, describeLostWriteJob(job))
	}
	return strings.Join(described, "; ")
}

func describeLostWriteJob(job DeliveryRunJob) string {
	at := func(t *time.Time) string {
		if t == nil {
			return "-"
		}
		return t.UTC().Format(time.RFC3339)
	}
	conclusion := func(c *DeliveryJobConclusion) string {
		if c == nil {
			return "-"
		}
		return string(*c)
	}
	step := "-"
	if job.ApplyStep != nil {
		step = *job.ApplyStep
	}
	return fmt.Sprintf("%s %s..%s %s, apply step %q %s", job.Name, at(job.StartedAt), at(job.CompletedAt),
		conclusion(job.Conclusion), step, conclusion(job.ApplyStepConclusion))
}

// completedWithConclusion is whether the store holds run id completed with a conclusion.
func completedWithConclusion(t *testing.T, ctx context.Context, pool *store.Pool, id int64) bool {
	t.Helper()
	var done bool
	if err := pool.QueryRow(ctx, `select completed_at is not null and conclusion is not null from delivery_runs where repo = $1 and run_id = $2`,
		deliveryRepo, id).Scan(&done); err != nil {
		t.Fatalf("read whether run %d is stored completed: %v", id, err)
	}
	return done
}

// A deploy run's in-progress delivery that finds the run's final jobs stored reads nothing, and
// claims no receipt: the proof holds only while the store holds it. A re-run then stores attempt
// 2 running, and GitHub loses attempt 2's completed delivery and job events. A repeat of the
// attempt-1 delivery reads the run, which GitHub now answers as attempt 2 completed, and its jobs,
// once each, and stores attempt 2's jobs. Main's repeat stores them too, where the delivery's
// first read found attempt 1 in progress and claimed only the run's receipt. Once attempt 2's
// final jobs are stored, a further repeat asks GitHub nothing.
//
// A release whose final-jobs check claimed the delivery's run and jobs receipts (effectRun,
// effectRunJobs) fails it: its repeat reads nothing, and the run keeps attempt 1's jobs.
func TestARepeatedDeployDeliveryWritesTheJobsOfALaterAttemptAfterItsFinalProofWasReplaced(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	const id = lostWriteLaterAttempt
	fake := newLostWriteRun(t, id, DeliveryRunKindDeploy)
	storeFinalAttempt(t, ctx, pool, id, DeliveryRunKindDeploy, 1)
	if asked := fake.deliver(t, ctx, pool, settings, "attempt-1-in-progress", "in_progress", 1); asked.all != 0 {
		t.Fatalf("control: the in-progress delivery of attempt 1, whose final jobs are stored, made %v; want none", asked)
	}

	fake.attempt.Store(2)
	if asked := fake.deliver(t, ctx, pool, settings, "attempt-2-in-progress", "in_progress", 2); asked.run != 1 || asked.jobs != 0 {
		t.Fatalf("control: attempt 2's in-progress delivery made %v; want one read of the run and none of its jobs", asked)
	}
	if stored, err := storedRunJobs(ctx, pool, deliveryRepo, id); err != nil || stored.attempt != 2 || stored.completed != nil || stored.final {
		t.Fatalf("control: run %d holds attempt %d, completed %t, final %t (%v); want attempt 2 running with no final jobs",
			id, stored.attempt, stored.completed != nil, stored.final, err)
	}

	fake.ended.Store(true)
	asked := fake.deliver(t, ctx, pool, settings, "attempt-1-in-progress", "in_progress", 1)
	if got, want := lostWriteJobs(t, ctx, pool, id), describeLostWriteJob(lostWriteJob(id, 2, nil)); asked.run != 1 || asked.jobs != 1 || got != want {
		t.Fatalf("the repeat of attempt 1's in-progress delivery, once GitHub answers attempt 2 completed, made %v and left run %d with the jobs [%s]; want one read of the run and one of its jobs, and attempt 2's jobs [%s]",
			asked, id, got, want)
	}
	if asked := fake.deliver(t, ctx, pool, settings, "attempt-1-in-progress", "in_progress", 1); asked.all != 0 {
		t.Fatalf("a further repeat, once attempt 2's final jobs are stored, made %v; want none", asked)
	}
}

// A deploy run's in-progress delivery that finds the run's final jobs stored reads nothing, and
// claims no receipt. A change of the production apply step then makes the stored jobs no longer
// final (runJobRowUnderOtherProduction): their production job records no apply step. A repeat of
// the delivery reads the run and its jobs, once each, and stores the production job with the new
// apply step's result, as main's repeat does where the delivery's first read found the run in
// progress. Once the jobs are final again under the new settings, a further repeat asks GitHub
// nothing.
//
// A release whose final-jobs check claimed the delivery's run and jobs receipts fails it: its
// repeat reads nothing, and the production job keeps no apply step.
func TestARepeatedDeployDeliveryWritesTheJobsUnderANewApplyStepAfterItsFinalProofWasReplaced(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	const id = lostWriteApplyChange
	fake := newLostWriteRun(t, id, DeliveryRunKindDeploy)
	storeFinalAttempt(t, ctx, pool, id, DeliveryRunKindDeploy, 1)
	if asked := fake.deliver(t, ctx, pool, settings, "apply-in-progress", "in_progress", 1); asked.all != 0 {
		t.Fatalf("control: the in-progress delivery, whose run's final jobs are stored, made %v; want none", asked)
	}

	settings.ProductionApplyStepName = new(lostWriteApplyStep)
	settings, err := PutSettings(ctx, pool, settings, model.Actor{Kind: "system", ID: "delivery-test"})
	if err != nil {
		t.Fatalf("set the production apply step: %v", err)
	}
	if stored, err := storedRunJobs(ctx, pool, deliveryRepo, id); err != nil || stored.final {
		t.Fatalf("control: after the apply step changed, run %d's jobs are final %t (%v); want not final, since they record no apply step", id, stored.final, err)
	}

	fake.ended.Store(true)
	asked := fake.deliver(t, ctx, pool, settings, "apply-in-progress", "in_progress", 1)
	if got, want := lostWriteJobs(t, ctx, pool, id), describeLostWriteJob(lostWriteJob(id, 1, new(lostWriteApplyStep))); asked.run != 1 || asked.jobs != 1 || got != want {
		t.Fatalf("the repeat of the in-progress delivery after the apply step changed made %v and left run %d with the jobs [%s]; want one read of the run and one of its jobs, and the jobs under the new apply step [%s]",
			asked, id, got, want)
	}
	if asked := fake.deliver(t, ctx, pool, settings, "apply-in-progress", "in_progress", 1); asked.all != 0 {
		t.Fatalf("a further repeat, once the jobs are final under the new apply step, made %v; want none", asked)
	}
}

// The job intake can see a job before the workflow intake stores the job's deploy run: an event
// of a run Dispatch does not track asks GitHub nothing and claims no receipt (effectJobEvent).
// Once the run is tracked, running with no final jobs, a repeat of the event schedules one read of
// the run's jobs, which stores the job, as main's repeat does, and claims the event's receipt. A
// further repeat schedules nothing.
//
// A release that claimed the receipt of an untracked run's job event fails it: its repeat
// schedules nothing, and the run holds no jobs.
func TestAJobEventOfARunTrackedAfterItReadsTheRunsJobsOnItsRepeat(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	const id = lostWriteJobEvent
	fake := newLostWriteRun(t, id, DeliveryRunKindDeploy)
	event := withDeliveryID(ctx, "job-event-before-its-run")
	receive := func() (armed int, asked lostWriteReads) {
		t.Helper()
		before := fake.reads()
		clock := fakeIntakeClock()
		holder := newJobIntake(tuningFor(t), nil, pool, nil, fake.client, clock, loadedSettingsCache(t, ctx, pool))
		holder.receive(event, jobPayload(deliveryRepo, id))
		armed = len(clock.Armed())
		clock.Advance(jobMaxWait)
		return armed, fake.since(before)
	}
	receipt := func() bool {
		t.Helper()
		claimed, err := effectClaimed(event, pool, effectJobEvent)
		if err != nil {
			t.Fatalf("read the job event's receipt: %v", err)
		}
		return claimed
	}

	if armed, asked := receive(); armed != 0 || asked.all != 0 {
		t.Fatalf("the job event of the untracked run %d armed %d reads and made %v; want none", id, armed, asked)
	}
	if receipt() {
		t.Errorf("the job event of the untracked run %d claimed its receipt; want none, since a read once the run is tracked can store its job", id)
	}

	if err := UpsertRun(ctx, pool, lostWriteStored(id, DeliveryRunKindDeploy, 1, false)); err != nil {
		t.Fatalf("track run %d, running: %v", id, err)
	}
	armed, asked := receive()
	if got, want := lostWriteJobs(t, ctx, pool, id), describeLostWriteJob(lostWriteJob(id, 1, nil)); armed != 1 || asked.run != 0 || asked.jobs != 1 || got != want {
		t.Fatalf("the repeat of the job event once run %d is tracked armed %d reads, made %v and left the run with the jobs [%s]; want one read of its jobs and the job [%s]",
			id, armed, asked, got, want)
	}
	if !receipt() {
		t.Fatal("the repeat whose read stored the run's jobs claimed no receipt; want it claimed")
	}
	if armed, asked := receive(); armed != 0 || asked.all != 0 {
		t.Fatalf("a further repeat armed %d reads and made %v; want none", armed, asked)
	}
}

// A pull-request checks run whose completed delivery GitHub lost. Its in-progress delivery, handled
// while GitHub answers the run unfinished, writes the run's row and owes no jobs read while that row
// stays unfinished. The checks reconcile then stores the run completed with its conclusion, and
// GitHub answers the run's jobs 404, so the reconcile marks them unfetchable
// (MarkRunJobsUnfetchable) and its later passes skip them (ListRunIDsSkippingJobs). Once the jobs
// endpoint answers again, a repeat of the in-progress delivery reads the run and its jobs, once
// each, stores the jobs and clears the mark, as main's repeat does. A further repeat asks GitHub
// nothing.
//
// A release whose delivery recorded that GitHub answered the run unfinished (run_unfinished)
// fails it: its repeat reads nothing, and the run keeps no jobs and the mark.
func TestARepeatedChecksDeliveryReadsTheJobsOfARunTheReconcileCompleted(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	const id = lostWriteReconciled
	fake := newLostWriteRun(t, id, DeliveryRunKindPRChecks)
	fake.handle(prChecksRunsRoute, func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 1, "workflow_runs": []any{fake.answer()}})
	})
	if asked := fake.deliver(t, ctx, pool, settings, "checks-in-progress", "in_progress", 1); asked.run != 1 || asked.jobs != 0 {
		t.Fatalf("control: the in-progress delivery made %v; want one read of the run and none of its jobs", asked)
	}

	fake.ended.Store(true)
	fake.unlisted.Store(true)
	before := fake.reads()
	NewReconcile(pool, fake.client, events.NewBroker(), NewAttributor()).runOnce(ctx)
	reconciled := fake.since(before)
	if completed, unfetchable := completedWithConclusion(t, ctx, pool, id), runJobsUnfetchable(t, ctx, pool, deliveryRepo, id); reconciled.jobs == 0 || !completed || !unfetchable {
		t.Fatalf("control: the reconcile made %v and left run %d completed with a conclusion %t, its jobs unfetchable %t; want a read of its jobs, the run completed and its jobs marked unfetchable",
			reconciled, id, completed, unfetchable)
	}
	if got := lostWriteJobs(t, ctx, pool, id); got != "" {
		t.Fatalf("control: after the reconcile, run %d holds the jobs [%s]; want none", id, got)
	}

	fake.unlisted.Store(false)
	asked := fake.deliver(t, ctx, pool, settings, "checks-in-progress", "in_progress", 1)
	got, want := lostWriteJobs(t, ctx, pool, id), describeLostWriteJob(lostWriteJob(id, 1, nil))
	if unfetchable := runJobsUnfetchable(t, ctx, pool, deliveryRepo, id); asked.run != 1 || asked.jobs != 1 || got != want || unfetchable {
		t.Fatalf("the repeat of the in-progress delivery of run %d, which the reconcile completed, made %v and left the jobs [%s], unfetchable %t; want one read of the run and one of its jobs, the jobs [%s] and no unfetchable mark",
			id, asked, got, unfetchable, want)
	}
	if asked := fake.deliver(t, ctx, pool, settings, "checks-in-progress", "in_progress", 1); asked.all != 0 {
		t.Fatalf("a further repeat, once the run's final jobs are stored, made %v; want none", asked)
	}
}

// A pull-request checks run stored completed with its conclusion and no jobs. A new delivery of
// the run, which GitHub answers with a stale unfinished run, commits its run receipt (effectRun)
// while UpsertRun keeps the completed row (runNotOlder). That receipt excuses no jobs read, since
// the stored row is completed: a repeat of the delivery, once GitHub answers the run completed,
// reads the run and its jobs, once each, and stores the jobs, as main's repeat does. A further
// repeat asks GitHub nothing.
//
// A release whose delivery recorded that GitHub answered the run unfinished (run_unfinished)
// fails it: its repeat reads nothing, and the run keeps no jobs.
func TestADeliveryThatFoundAStaleUnfinishedAnswerStillReadsTheJobsOfACompletedRun(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	const id = lostWriteStaleAnswer
	fake := newLostWriteRun(t, id, DeliveryRunKindPRChecks)
	if err := UpsertRun(ctx, pool, lostWriteStored(id, DeliveryRunKindPRChecks, 1, true)); err != nil {
		t.Fatalf("store run %d completed: %v", id, err)
	}

	if asked := fake.deliver(t, ctx, pool, settings, "stale-in-progress", "in_progress", 1); asked.run != 1 || asked.jobs != 0 {
		t.Fatalf("control: the delivery GitHub answered with a stale unfinished run made %v; want one read of the run and none of its jobs", asked)
	}
	if effects, completed := appliedEffects(t, ctx, pool, "stale-in-progress"), completedWithConclusion(t, ctx, pool, id); effects[effectRun] != 1 || !completed {
		t.Fatalf("control: after the stale answer the delivery holds %v and run %d is completed with a conclusion %t; want the run receipt and the completed row kept",
			effects, id, completed)
	}

	fake.ended.Store(true)
	asked := fake.deliver(t, ctx, pool, settings, "stale-in-progress", "in_progress", 1)
	if got, want := lostWriteJobs(t, ctx, pool, id), describeLostWriteJob(lostWriteJob(id, 1, nil)); asked.run != 1 || asked.jobs != 1 || got != want {
		t.Fatalf("the repeat of the delivery once GitHub answers run %d completed made %v and left the jobs [%s]; want one read of the run and one of its jobs, and the jobs [%s]",
			id, asked, got, want)
	}
	if asked := fake.deliver(t, ctx, pool, settings, "stale-in-progress", "in_progress", 1); asked.all != 0 {
		t.Fatalf("a further repeat, once the run's final jobs are stored, made %v; want none", asked)
	}
}
