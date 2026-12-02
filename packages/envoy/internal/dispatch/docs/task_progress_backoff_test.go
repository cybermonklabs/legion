package docs

import (
	"slices"
	"testing"
	"time"
)

// TestTaskProgressRetriesKeepTheirSchedules: the reconciliation's two retry schedules, read as
// their loops read them.
//
// The boot retries (runTaskProgressReconciliation) wait 1 s after the boot pass and twice as long
// before each retry after it, read as the loop reads them from taskProgressBootRetryFirst:
// taskProgressBootBackoff's Next of nothing, then Next of the wait the last retry used, six
// times. The six end at 32 s, before the 1 min ceiling, so the schedule is read on past them too:
// Next of 32 s and of 1 min is 1 min, so a wrong ceiling fails it.
//
// A pass's retries of a failed or short batch (ReconcileTaskProgress) wait 200 ms before the
// first, doubling to 1 s by the attempt: taskProgressPassBackoff's Ceiling of each of its five.
func TestTaskProgressRetriesKeepTheirSchedules(t *testing.T) {
	t.Parallel()
	boot := taskProgressBootBackoff(taskProgressBootRetryFirst)
	wantBoot := []time.Duration{
		time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second,
	}
	var gotBoot []time.Duration
	var wait time.Duration
	for range taskProgressBootRetries {
		wait = boot.Next(wait)
		gotBoot = append(gotBoot, wait)
	}
	if !slices.Equal(gotBoot, wantBoot) {
		t.Fatalf("the boot retries' waits = %v, want %v", gotBoot, wantBoot)
	}
	for _, previous := range []time.Duration{32 * time.Second, time.Minute} {
		if next := boot.Next(previous); next != time.Minute {
			t.Fatalf("the boot retries' wait after %v = %v, want the 1m0s ceiling", previous, next)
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
