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
// (runTaskProgressReconciliation) are 1 s after the first such pass and twice as long after each
// later one, read as the loop reads them: the schedule a server's nil test seam gives
// (retryBackoffInForce, taskProgressRetryBackoff), Next of nothing, then Next of the wait the last
// pass used. Read past 32 s, Next of 32 s and of 1 min is 1 min, so a wrong ceiling fails it.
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
	var wait time.Duration
	for range wantLoop {
		wait = loop.Next(wait)
		gotLoop = append(gotLoop, wait)
	}
	if !slices.Equal(gotLoop, wantLoop) {
		t.Fatalf("the loop's retry waits = %v, want %v", gotLoop, wantLoop)
	}
	for _, previous := range []time.Duration{32 * time.Second, time.Minute} {
		if next := loop.Next(previous); next != time.Minute {
			t.Fatalf("the loop's retry wait after %v = %v, want the 1m0s ceiling", previous, next)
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
