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

// relistPassing is GitHub's whole listing of the jobs of attempt 1 of run id: the production job
// completed with success (lostWriteJob), its apply step succeeded.
func relistPassing(id int64) map[string]any {
	job := lostWriteJob(id, 1, nil)
	return map[string]any{"total_count": 1, "jobs": []map[string]any{{
		"name": job.Name, "status": "completed", "conclusion": string(*job.Conclusion), "run_attempt": 1,
		"started_at": job.StartedAt.Format(time.RFC3339), "completed_at": job.CompletedAt.Format(time.RFC3339),
		"steps": []map[string]any{{"name": lostWriteApplyStep, "status": "completed", "conclusion": "success"}},
	}}}
}

// A pull-request checks run whose completed delivery GitHub lost. Its in-progress delivery,
// handled while GitHub answers the run unfinished, writes the run's row unfinished and no jobs. A
// repeat of that delivery (a take-over's replay, or a redelivery), once GitHub answers the run
// completed, reads the run and its jobs, once each, and stores the jobs, as main's repeat does.
// The row stays unfinished: the delivery holds its run receipt (effectRun), so UpsertRun writes
// no row for it. The checks reconcile then stores the run completed with its conclusion, and
// GitHub answers the run's jobs 404. MarkRunJobsUnfetchable writes no mark, as the run's jobs are
// stored. The next replay reads once after the endpoint recovers and proves the terminal jobs.
// Only the replay after that proof asks GitHub nothing.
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
	effects := appliedEffects(t, ctx, pool, "checks-before-the-reconcile")
	if completed := completedWithConclusion(t, ctx, pool, id); effects[effectRun]+effects["run pr_checks"] != 1 ||
		effects[effectRunJobs]+effects["run_jobs pr_checks"] != 0 || completed {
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
	fake.unlisted.Store(false)
	if asked := fake.deliver(t, ctx, pool, settings, "checks-before-the-reconcile", "in_progress", 1); asked.run != 1 || asked.jobs != 1 {
		t.Fatalf("a repeat after the jobs endpoint recovered made %v; want one run read and one listing to prove the terminal jobs", asked)
	}
	if stored, err := storedRunJobs(ctx, pool, deliveryRepo, id); err != nil || stored.attempt != 1 || !stored.final {
		t.Fatalf("after the successful listing, run %d holds %+v, %v; want final jobs of attempt 1", id, stored, err)
	}
	if asked := fake.deliver(t, ctx, pool, settings, "checks-before-the-reconcile", "in_progress", 1); asked.all != 0 {
		t.Fatalf("a repeat with terminal proof for attempt 1 made %v; want none", asked)
	}
}
