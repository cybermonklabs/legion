package delivery

import "testing"

func TestAReplayedWorkflowDeliveryReadsJobsWhenTheAttemptIsNewerOrUnproved(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		eventAttempt int
		shortListing bool
	}{
		{name: "delivery names attempt 2", eventAttempt: 2},
		{name: "stored jobs listing was short", eventAttempt: 1, shortListing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			const id = 996
			failed, passed := rerunFailedProduction(), rerunPassedProduction()
			failed["run_attempt"], passed["run_attempt"] = 1, 2
			fake := newRerunRun(t, id, DeliveryRunKindDeploy, failed)
			fake.ended.Store(true)
			if tc.shortListing {
				fake.listing.Store(new(map[string]any{"total_count": 2, "jobs": []map[string]any{failed}}))
			}
			if err := fake.deliver(ctx, pool, settings, "replayed-in-progress", "in_progress", tc.eventAttempt); err != nil {
				t.Fatalf("handle the original in-progress delivery: %v", err)
			}
			wantStored := "attempt 1, completed true, final jobs true"
			if tc.shortListing {
				wantStored = "attempt 1, completed true, final jobs false"
			}
			if stored, got := rerunStored(t, ctx, pool, id), jobReplayRow(t, ctx, pool, id, jobReplayProduction); stored != wantStored || got != describeRerunFailed() {
				t.Fatalf("control: run %d = %s and production job [%s], want %s and failure [%s]",
					id, stored, got, wantStored, describeRerunFailed())
			}

			fake.list(passed)
			reads, listings := fake.runReads.Load(), fake.listings.Load()
			if err := fake.deliver(ctx, pool, settings, "replayed-in-progress", "in_progress", tc.eventAttempt); err != nil {
				t.Fatalf("replay while the run endpoint still answers attempt 1: %v", err)
			}
			got, read, listed := jobReplayRow(t, ctx, pool, id, jobReplayProduction), fake.runReads.Load()-reads, fake.listings.Load()-listings
			if want := describeRerunPassed(); got != want || read != 1 || listed != 1 {
				t.Fatalf("replay read the run %d times, listed jobs %d times and stored the production job [%s], want one read, one listing and the passing attempt-2 job [%s]",
					read, listed, got, want)
			}
			if stored := rerunStored(t, ctx, pool, id); stored != "attempt 1, completed true, final jobs false" {
				t.Errorf("the mismatched listing left %s, want the run's attempt 1 without a final proof from attempt 2", stored)
			}
		})
	}
}
