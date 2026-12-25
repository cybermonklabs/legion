package delivery

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An older attempt's jobs response can return after another writer stored the
// next attempt's final jobs. It must not replace those jobs while retaining
// the next attempt's proof, which would make later passes skip the bad rows,
// and it fails nothing: the newer attempt overtook it.
func TestAnOlderAttemptListingCannotReplaceANewerFinalListing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	const runID = 1004
	github := newStoredJobsGitHub(t)
	client := github.fake.newTestClient()
	reconcile := NewReconcile(pool, client, events.NewBroker(), NewAttributor())
	github.endAttempt1WithReleaseFailed(runID)
	storedNewer := make(chan error, 1)
	github.beforeJobs(func() {
		github.beforeJobs(nil)
		github.endAttempt2WithReleaseSucceeded(runID)
		storedNewer <- func() error {
			run := runningCheckRun(runID, 2, "2024-01-01T02:20:00Z")
			run.CompletedAt = ptrTime("2024-01-01T02:30:00Z")
			conclusion := DeliveryRunConclusionSuccess
			run.Conclusion = &conclusion
			if err := UpsertRun(ctx, pool, run); err != nil {
				return err
			}
			listedJobs, _, err := ListWorkflowRunJobs(ctx, fakeIntakeClock(), client, "acme", "widgets", runID)
			if err != nil {
				return err
			}
			jobs := RunJobs("acme/widgets", runID, listedJobs, Production{})
			return UpsertRunJobs(ctx, pool, "acme/widgets", runID, run.RunAttempt, jobs, ListedAfterEnd(run.RunAttempt))
		}()
	})

	backfillErr := backfillStoredJobsWindow(ctx, reconcile, settings.Production())
	if err := testwait.Receive(t, "the newer attempt's final listing", storedNewer); err != nil {
		t.Fatalf("store attempt 2 while attempt 1's listing is in flight: %v", err)
	}
	if backfillErr != nil {
		t.Fatalf("attempt 1's late jobs read returned %v, want no error: a newer attempt overtook it", backfillErr)
	}
	requireStoredFinalJobAttempt(t, ctx, pool, runID, 2)
	requireStoredJob(t, ctx, pool, runID, "release", DeliveryJobConclusionSuccess, "2024-01-01T02:29:00Z")

	before := github.requestsOf(runID)
	requireStoredJobsBackfill(t, ctx, reconcile, settings.Production())
	if got := github.requestsOf(runID) - before; got != 0 {
		t.Fatalf("the backfill after the stale read made %d jobs requests, want none", got)
	}
	requireStoredFinalJobAttempt(t, ctx, pool, runID, 2)
	requireStoredJob(t, ctx, pool, runID, "release", DeliveryJobConclusionSuccess, "2024-01-01T02:29:00Z")
}
