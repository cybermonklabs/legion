package docs

import (
	"slices"
	"testing"
	"time"
)

// TestTaskProgressRetriesKeepTheirSchedules: the reconciliation's two retry schedules, read as
// their loops read them.
//
// The loop's due times after a pass that left an owed issue it could not lock or record
// (RunTaskProgressReconciliation) are 1 s after the first such pass and twice as long after each
// later one, read as the loop reads them: the schedule a server's nil test seam gives
// (retryBackoffInForce), one Next for each pass that left an owed issue. Read past 32 s, the next
// two are 1 min each, so a wrong ceiling fails it.
//
// A pass's retries of a failed or short batch (ReconcileTaskProgress) wait 200 ms before the
// first, doubling to 1 s by the attempt: taskProgressPassBackoff's Ceiling of each of its five.
func TestTaskProgressRetriesKeepTheirSchedules(t *testing.T) {
	t.Parallel()
	var server *taskProgressTest
	loop := server.retryBackoffInForce()
	wantLoop := []time.Duration{
		time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second,
	}
	var gotLoop []time.Duration
	for range wantLoop {
		gotLoop = append(gotLoop, loop.Next())
	}
	if !slices.Equal(gotLoop, wantLoop) {
		t.Fatalf("the loop's retry waits = %v, want %v", gotLoop, wantLoop)
	}
	for range 2 {
		if next := loop.Next(); next != time.Minute {
			t.Fatalf("the loop's retry wait past 32s = %v, want the 1m0s ceiling", next)
		}
	}

	wantPass := []time.Duration{
		200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond, time.Second, time.Second,
	}
	var gotPass []time.Duration
	for attempt := 1; attempt <= taskProgressPassRetries; attempt++ {
		gotPass = append(gotPass, taskProgressPassBackoff.Ceiling(attempt))
	}
	if !slices.Equal(gotPass, wantPass) {
		t.Fatalf("a pass's waits before its retries = %v, want %v", gotPass, wantPass)
	}
}
