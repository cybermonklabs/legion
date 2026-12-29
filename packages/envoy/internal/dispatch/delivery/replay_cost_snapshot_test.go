package delivery

import (
	"testing"
)

// The test of this file pins a limit of this branch against main, so it is not among the tests that
// run at main (replay_cost_reruns_test.go): main writes the row it describes and this branch does
// not.

const rerunSnapshot = 996

// A deploy run's in-progress delivery holds its run receipt only, and the run's completed delivery
// stored attempt 1 completed with its production job failed. GitHub re-runs the run, and its two
// endpoints answer different snapshots: the run still answers attempt 1 completed, while the jobs
// listing already answers attempt 2's passing production job. On the replay of the in-progress
// delivery, main reads the run, passes the run's attempt (1) to UpsertRunJobs, which takes the
// listing under the stored attempt 1 (RunJobs drops each job's own attempt), and so replaces the
// failed production row with attempt 2's passing one.
//
// This branch reads the run once and stops there: GitHub's attempt is not later than the attempt
// whose final jobs the store holds, so the delivery is handled. The failed production row of
// attempt 1 stays, and attempt 2's row is written by attempt 2's own delivery or by a job event of
// attempt 2, each of which reads the jobs under attempt 2. A named limit: it needs the two
// endpoints to answer different attempts within one delivery.
func TestAReplayedDeliveryLeavesTheJobsOfADisagreeingRunAndJobsSnapshot(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	const id = rerunSnapshot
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

	// The jobs endpoint answers attempt 2's jobs while the run endpoint still answers attempt 1.
	fake.list(rerunPassedProduction())
	reads, listings := fake.runReads.Load(), fake.listings.Load()
	if err := fake.deliver(ctx, pool, settings, "attempt-1-in-progress", "in_progress", 1); err != nil {
		t.Fatalf("replay the in-progress delivery under the disagreeing snapshots: %v", err)
	}
	got, read, listed := jobReplayRow(t, ctx, pool, id, jobReplayProduction), fake.runReads.Load()-reads, fake.listings.Load()-listings
	if want := describeRerunFailed(); got != want || read != 1 || listed != 0 {
		t.Fatalf("the replay under a run answering attempt 1 and a jobs listing answering attempt 2 read the run %d times, listed the jobs %d times and left the production job [%s]; want one run read, no listing and attempt 1's failure [%s], the limit this branch holds against main, which writes the listing under attempt 1",
			read, listed, got, want)
	}
}
