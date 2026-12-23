package delivery

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// A legacy replica's delayed jobs write knows nothing of jobs_final_attempt.
// If it replaces a newer attempt's finished job, a later pass must repair that
// job rather than skip it using the newer attempt's retained proof.
func TestALegacyJobsWriteCannotLeaveANewerFinalProofOnStaleJobs(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	const runID = 1005
	github := newStoredJobsGitHub(t)
	reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())
	github.endAttempt2WithReleaseSucceeded(runID)
	reconcile.runOnce(ctx)
	requireStoredFinalJobAttempt(t, ctx, pool, runID, 2)
	requireStoredJob(t, ctx, pool, runID, "build", DeliveryJobConclusionSuccess, "2024-01-01T02:25:00Z")

	// This previous-release SQL writes build as completed at 02:05 while
	// leaving the run's attempt and the new proof column alone.
	storeLegacyFinishedBuildListing(t, ctx, pool, runID)
	reconcile.runOnce(ctx)
	requireStoredFinalJobAttempt(t, ctx, pool, runID, 2)
	requireStoredJob(t, ctx, pool, runID, "build", DeliveryJobConclusionSuccess, "2024-01-01T02:25:00Z")
}
