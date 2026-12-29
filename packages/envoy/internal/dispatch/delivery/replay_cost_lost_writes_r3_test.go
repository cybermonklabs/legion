package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// The tests of this file hold more writes of a run's jobs that a repeat of a delivery makes, as
// main's repeat makes them (see replay_cost_lost_writes_test.go): a job event whose whole listing
// did not store its job as the event reported it, a job event whose stored job a change of the
// production settings replaced, and a pull-request checks delivery repeated before the checks
// reconcile completed its row.

const (
	relistStale           = 966
	relistEmpty           = 967
	relistApplyChange     = 975
	relistReconciledLater = 976
)

// relistRun is a fake GitHub of the jobs of one run: it answers the listing set last (list),
// counts its reads of the run's jobs, and counts every request, token mints and installation
// reads included.
type relistRun struct {
	*fakeGitHub
	client              *githubapp.Client
	listing             atomic.Pointer[map[string]any]
	jobsReads, requests atomic.Int32
}

func newRelistRun(t *testing.T, id int64, listing map[string]any) *relistRun {
	t.Helper()
	f := &relistRun{fakeGitHub: newFakeGitHub(t)}
	f.list(listing)
	f.handle(fmt.Sprintf("GET /repos/acme/widgets/actions/runs/%d/jobs", id), func(w http.ResponseWriter, _ *http.Request) {
		f.jobsReads.Add(1)
		mustEncode(t, w, *f.listing.Load())
	})
	f.client = newAppClient(t, githubtest.Spec{Record: func(*http.Request) { f.requests.Add(1) }, Handle: f.mux.ServeHTTP})
	return f
}

// list sets the listing GitHub answers from now on.
func (f *relistRun) list(listing map[string]any) { f.listing.Store(&listing) }

// receive hands payload to a new job intake (a new holder), under the delivery id of event, and
// runs the read it schedules. It answers how many reads the event armed and what the read asked
// of GitHub (no run reads: the job intake reads only the run's jobs).
func (f *relistRun) receive(t *testing.T, ctx context.Context, pool *store.Pool, event context.Context, payload string) (int, lostWriteReads) {
	t.Helper()
	jobs, all := f.jobsReads.Load(), f.requests.Load()
	clock := fakeIntakeClock()
	holder := newJobIntake(tuningFor(t), nil, pool, nil, f.client, clock, loadedSettingsCache(t, ctx, pool))
	holder.receive(event, payload)
	armed := len(clock.Armed())
	clock.Advance(jobMaxWait)
	return armed, lostWriteReads{jobs: f.jobsReads.Load() - jobs, all: f.requests.Load() - all}
}

// relistPassing is GitHub's whole listing of the jobs of attempt 1 of run id: the production job
// completed with success (lostWriteJob), its apply step succeeded.
func relistPassing(id int64) map[string]any {
	job := lostWriteJob(id, 1, nil)
	return map[string]any{"total_count": 1, "jobs": []map[string]any{{
		"name": job.Name, "status": "completed", "conclusion": string(*job.Conclusion),
		"started_at": job.StartedAt.Format(time.RFC3339), "completed_at": job.CompletedAt.Format(time.RFC3339),
		"steps": []map[string]any{{"name": lostWriteApplyStep, "status": "completed", "conclusion": "success"}},
	}}}
}

// relistJobEvent is the job event Envoy publishes for the production job of attempt 1 of run id
// once the job completed: its name, its start, its end and its conclusion, as relistPassing lists
// the job.
func relistJobEvent(t *testing.T, id int64) string {
	t.Helper()
	job := lostWriteJob(id, 1, nil)
	payload, err := json.Marshal(map[string]string{
		"kind": "job", "repo": deliveryRepo, "run_id": fmt.Sprint(id), "job_id": "9001",
		"name": job.Name, "status": "completed", "conclusion": string(*job.Conclusion),
		"started_at": job.StartedAt.Format(time.RFC3339), "completed_at": job.CompletedAt.Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("encode the job event of run %d: %v", id, err)
	}
	return string(payload)
}

// jobEventClaimed is whether the job event of event holds its receipt (effectJobEvent).
func jobEventClaimed(t *testing.T, event context.Context, pool *store.Pool) bool {
	t.Helper()
	claimed, err := effectClaimed(event, pool, effectJobEvent)
	if err != nil {
		t.Fatalf("read the job event's receipt: %v", err)
	}
	return claimed
}

// A job event reports the production job of a tracked running deploy run completed. The read it
// schedules gets a whole listing (as many job names as GitHub counts) that does not hold the job
// as the event reported it: in case "stale" GitHub lists the job still running, with no end and no
// conclusion; in case "empty" GitHub lists no job at all, total_count 0. The event claims no
// receipt (effectJobEvent). Once GitHub lists the job completed, a repeat of the event reads the
// run's jobs once, stores the job completed with its conclusion, and claims the receipt, as
// main's repeat reads and stores them. A further repeat asks GitHub nothing.
//
// A release that claims the receipt of every event of a whole listing fails it: the first read
// claims the receipt, its repeat schedules nothing, and the run keeps the stale job or no job.
func TestAJobEventWhoseWholeListingWasStaleOrEmptyReadsItsJobAgainOnItsRepeat(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		id    int64
		first func(id int64) map[string]any
		// stored is what the store holds of the run's jobs after the first listing.
		stored func(id int64) string
	}{{
		name: "stale",
		id:   relistStale,
		first: func(id int64) map[string]any {
			job := lostWriteJob(id, 1, nil)
			return map[string]any{"total_count": 1, "jobs": []map[string]any{{
				"name": job.Name, "status": "in_progress", "started_at": job.StartedAt.Format(time.RFC3339),
			}}}
		},
		stored: func(id int64) string {
			job := lostWriteJob(id, 1, nil)
			job.CompletedAt, job.Conclusion = nil, nil
			return describeLostWriteJob(job)
		},
	}, {
		name:   "empty",
		id:     relistEmpty,
		first:  func(int64) map[string]any { return map[string]any{"total_count": 0, "jobs": []map[string]any{}} },
		stored: func(int64) string { return "" },
	}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			if err := UpsertRun(ctx, pool, lostWriteStored(c.id, DeliveryRunKindDeploy, 1, false)); err != nil {
				t.Fatalf("track run %d, running: %v", c.id, err)
			}
			fake := newRelistRun(t, c.id, c.first(c.id))
			event := withDeliveryID(ctx, "completed-job-"+c.name)
			payload := relistJobEvent(t, c.id)

			armed, asked := fake.receive(t, ctx, pool, event, payload)
			if got, want := lostWriteJobs(t, ctx, pool, c.id), c.stored(c.id); armed != 1 || asked.jobs != 1 || got != want {
				t.Fatalf("control: the job event armed %d reads, made %v and left run %d with the jobs [%s]; want one read of its jobs, which stores the %s listing [%s]",
					armed, asked, c.id, got, c.name, want)
			}
			if jobEventClaimed(t, event, pool) {
				t.Errorf("the job event whose whole listing was %s claimed its receipt; want none, since the store does not hold its job completed", c.name)
			}

			fake.list(relistPassing(c.id))
			armed, asked = fake.receive(t, ctx, pool, event, payload)
			if got, want := lostWriteJobs(t, ctx, pool, c.id), describeLostWriteJob(lostWriteJob(c.id, 1, nil)); armed != 1 || asked.jobs != 1 || got != want {
				t.Fatalf("the repeat of the job event, once GitHub lists its job completed, armed %d reads, made %v and left run %d with the jobs [%s]; want one read of its jobs and the job completed [%s]",
					armed, asked, c.id, got, want)
			}
			if !jobEventClaimed(t, event, pool) {
				t.Fatal("the repeat whose read stored the job as the event reported it claimed no receipt; want it claimed")
			}
			if armed, asked := fake.receive(t, ctx, pool, event, payload); armed != 0 || asked.all != 0 {
				t.Fatalf("a further repeat armed %d reads and made %v; want none", armed, asked)
			}
		})
	}
}

// A job event of a tracked running deploy run is handled: a whole listing stores its job completed
// under production settings with no apply step, and the event claims its receipt. The production
// apply step then changes, so the stored production job is under other production settings: it
// records no apply step (runJobRowUnderOtherProduction). A repeat of the event reads the run's
// jobs once and stores the production job with the new apply step's result, as main's repeat
// does. A further repeat asks GitHub nothing.
//
// A release whose job event receipt holds whatever the store holds fails it: the repeat schedules
// nothing, and the production job keeps no apply step.
func TestAHandledJobEventReadsItsJobAgainAfterTheProductionSettingsChanged(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	const id = relistApplyChange
	if err := UpsertRun(ctx, pool, lostWriteStored(id, DeliveryRunKindDeploy, 1, false)); err != nil {
		t.Fatalf("track run %d, running: %v", id, err)
	}
	fake := newRelistRun(t, id, relistPassing(id))
	event := withDeliveryID(ctx, "completed-job-before-the-apply-step")
	payload := relistJobEvent(t, id)

	armed, asked := fake.receive(t, ctx, pool, event, payload)
	if got, want := lostWriteJobs(t, ctx, pool, id), describeLostWriteJob(lostWriteJob(id, 1, nil)); armed != 1 || asked.jobs != 1 || got != want {
		t.Fatalf("control: the job event armed %d reads, made %v and left run %d with the jobs [%s]; want one read of its jobs and the job with no apply step [%s]",
			armed, asked, id, got, want)
	}
	if !jobEventClaimed(t, event, pool) {
		t.Fatal("control: the job event whose whole listing stored its job completed claimed no receipt; want it claimed")
	}
	if armed, asked := fake.receive(t, ctx, pool, event, payload); armed != 0 || asked.all != 0 {
		t.Fatalf("control: a repeat before the settings changed armed %d reads and made %v; want none", armed, asked)
	}

	settings.ProductionApplyStepName = new(lostWriteApplyStep)
	if _, err := PutSettings(ctx, pool, settings, model.Actor{Kind: "system", ID: "delivery-test"}); err != nil {
		t.Fatalf("set the production apply step: %v", err)
	}
	armed, asked = fake.receive(t, ctx, pool, event, payload)
	if got, want := lostWriteJobs(t, ctx, pool, id), describeLostWriteJob(lostWriteJob(id, 1, new(lostWriteApplyStep))); armed != 1 || asked.jobs != 1 || got != want {
		t.Fatalf("the repeat of the job event after the apply step changed armed %d reads, made %v and left run %d with the jobs [%s]; want one read of its jobs and the job under the new apply step [%s]",
			armed, asked, id, got, want)
	}
	if armed, asked := fake.receive(t, ctx, pool, event, payload); armed != 0 || asked.all != 0 {
		t.Fatalf("a further repeat, once the job is stored under the new apply step, armed %d reads and made %v; want none", armed, asked)
	}
}

// A pull-request checks run whose completed delivery GitHub lost. Its in-progress delivery,
// handled while GitHub answers the run unfinished, writes the run's row unfinished and no jobs. A
// repeat of that delivery (a take-over's replay, or a redelivery), once GitHub answers the run
// completed, reads the run and its jobs, once each, and stores the jobs, as main's repeat does.
// The row stays unfinished: the delivery holds its run receipt (effectRun), so UpsertRun writes
// no row for it. The checks reconcile then stores the run completed with its conclusion, and
// GitHub answers the run's jobs 404. MarkRunJobsUnfetchable writes no mark, as the run's jobs are
// stored. At the end the store holds the run's jobs and no unfetchable mark, and a further repeat
// of the delivery asks GitHub nothing.
//
// A release that takes a checks delivery whose run's stored row is unfinished as handled fails
// it: the repeat reads nothing, the reconcile marks the run's jobs unfetchable, and the store
// holds no jobs of the run.
func TestAChecksDeliveryRepeatedBeforeItsRowCompletedWritesTheJobsTheReconcileCouldNotRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	const id = relistReconciledLater
	fake := newLostWriteRun(t, id, DeliveryRunKindPRChecks)
	fake.handle(prChecksRunsRoute, func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 1, "workflow_runs": []any{fake.answer()}})
	})
	if asked := fake.deliver(t, ctx, pool, settings, "checks-before-the-reconcile", "in_progress", 1); asked.run != 1 || asked.jobs != 0 {
		t.Fatalf("control: the in-progress delivery made %v; want one read of the run and none of its jobs", asked)
	}
	if effects, completed := appliedEffects(t, ctx, pool, "checks-before-the-reconcile"), completedWithConclusion(t, ctx, pool, id); effects[effectRun] != 1 || effects[effectRunJobs] != 0 || completed {
		t.Fatalf("control: after the in-progress delivery it holds %v and run %d is completed %t; want the run receipt, no jobs receipt and the row unfinished",
			effects, id, completed)
	}

	fake.ended.Store(true)
	asked := fake.deliver(t, ctx, pool, settings, "checks-before-the-reconcile", "in_progress", 1)
	if got, want := lostWriteJobs(t, ctx, pool, id), describeLostWriteJob(lostWriteJob(id, 1, nil)); asked.run != 1 || asked.jobs != 1 || got != want {
		t.Errorf("the repeat of the in-progress delivery, once GitHub answers run %d completed, made %v and left the jobs [%s]; want one read of the run and one of its jobs, and the jobs [%s]",
			id, asked, got, want)
	}
	if completedWithConclusion(t, ctx, pool, id) {
		t.Fatalf("control: the repeat stored run %d completed; want the row unfinished, so the reconcile completes it after the repeat", id)
	}

	fake.unlisted.Store(true)
	before := fake.reads()
	NewReconcile(pool, fake.client, events.NewBroker(), NewAttributor()).runOnce(ctx)
	reconciled := fake.since(before)
	if completed := completedWithConclusion(t, ctx, pool, id); reconciled.jobs == 0 || !completed {
		t.Fatalf("control: the reconcile made %v and left run %d completed with a conclusion %t; want a read of its jobs (answered 404) and the run completed",
			reconciled, id, completed)
	}
	got, want := lostWriteJobs(t, ctx, pool, id), describeLostWriteJob(lostWriteJob(id, 1, nil))
	if unfetchable := runJobsUnfetchable(t, ctx, pool, deliveryRepo, id); got != want || unfetchable {
		t.Fatalf("after the reconcile, run %d holds the jobs [%s] and its jobs are marked unfetchable %t; want the jobs [%s] and no mark",
			id, got, unfetchable, want)
	}
	if asked := fake.deliver(t, ctx, pool, settings, "checks-before-the-reconcile", "in_progress", 1); asked.all != 0 {
		t.Fatalf("a further repeat, once the delivery wrote the run's jobs, made %v; want none", asked)
	}
}
