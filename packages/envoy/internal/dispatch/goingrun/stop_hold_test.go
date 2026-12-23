package goingrun

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// stopApplication names the pool of the stop a test holds a run's row against.
const stopApplication = "going-run-stop"

// A stop of a run whose row another transaction holds, as the recovery's batch, the sweep or a
// worker's end does, for storetest.InvocationHoldSpan: the stop's lock of the row is refused at
// once, its attempt rolls back, and it waits for the row in tries outside any transaction, so no
// transaction of it stays open 5 s; once the holder lets go it stops the run in a transaction that
// began after the release.
//
//nolint:paralleltest // the witness's samplers judge gaps of 100 ms between their reads, which the package's tests beside it could stretch.
func TestAStopWaitsForItsRunsHeldRowOutsideItsTransaction(t *testing.T) {
	database := storetest.Open(t)
	run := createTestRun(t, database.Pool, "alice")
	storetest.RecordInvocationWrites(t, database, "going_runs")
	named := storetest.InvocationStore(t, database, stopApplication)
	hold := storetest.InvocationRows(`select 1 from going_runs where id = '` + run.ID + `'::uuid for update`)
	err, invocation := storetest.WitnessInvocation(t, database, stopApplication, hold, func(ctx context.Context) error {
		return Stop(ctx, named.Pool, run.ID, "alice", "held")
	})
	if err != nil {
		t.Fatalf("stop the run once its row was let go: %v", err)
	}
	invocation.RequireMovedWait(t)
	var state string
	if err := database.Pool.QueryRow(t.Context(), `select state from going_runs where id = $1::uuid`, run.ID).Scan(&state); err != nil || state != "stopped" {
		t.Fatalf("the run's state is %q, %v; want stopped", state, err)
	}
}
