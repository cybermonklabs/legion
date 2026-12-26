package delivery

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func TestALegacyJobsCompleteMarkerDoesNotHideJobsCreatedAfterItsListing(t *testing.T) {
	t.Parallel()
	for _, endedBeforeUpgrade := range []bool{false, true} {
		name := "run still running"
		if endedBeforeUpgrade {
			name = "run already ended"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			github := newStoredJobsGitHub(t)
			reconcile := NewReconcile(pool, github.fake.newTestClient(), events.NewBroker(), NewAttributor())
			if err := UpsertRun(ctx, pool, runningCheckRun(995, 1, "2024-01-01T02:00:00Z")); err != nil {
				t.Fatalf("store the running run: %v", err)
			}
			build := listedJob("build", "2024-01-01T02:00:00Z", "2024-01-01T02:05:00Z", "success")
			github.answerJobs(995, build)
			intake := newJobIntake(tuningFor(t), nil, pool, nil, github.fake.newTestClient(), fakeIntakeClock(), nil)
			intake.read(ctx, runKey{repo: "acme/widgets", runID: 995}, Production{})
			requireStoredJob(t, ctx, pool, 995, "build", DeliveryJobConclusionSuccess, "2024-01-01T02:05:00Z")

			if _, err := pool.Exec(ctx, `update delivery_runs set jobs_complete = true where repo = 'acme/widgets' and run_id = 995`); err != nil {
				t.Fatalf("store the previous build's completion marker: %v", err)
			}
			if endedBeforeUpgrade {
				run := runningCheckRun(995, 1, "2024-01-01T02:00:00Z")
				run.CompletedAt = ptrTime("2024-01-01T02:10:00Z")
				conclusion := DeliveryRunConclusion("success")
				run.Conclusion = &conclusion
				if err := UpsertRun(ctx, pool, run); err != nil {
					t.Fatalf("store the run's end without its final jobs: %v", err)
				}
			}

			github.answerJobs(995, build, listedJob("release", "2024-01-01T02:06:00Z", "2024-01-01T02:09:00Z", "success"))
			github.list(listedRun(995, 1, "2024-01-01T02:00:00Z", "2024-01-01T02:10:00Z"))
			reconcile.runOnce(ctx)
			requireStoredJob(t, ctx, pool, 995, "release", DeliveryJobConclusionSuccess, "2024-01-01T02:09:00Z")
		})
	}
}
