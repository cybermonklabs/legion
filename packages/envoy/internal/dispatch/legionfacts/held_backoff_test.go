package legionfacts

import (
	"slices"
	"testing"
	"time"
)

// TestAHeldPassRetryKeepsItsSchedule reads the schedule Run takes for the passes that held an input
// back (heldBackoff): 250 ms (horizonRetry) doubling to the 10 s of PassRetry, which it then holds,
// and from 250 ms again once it is reset. So a change of its first wait or its longest, or the two
// swapped, fails it.
func TestAHeldPassRetryKeepsItsSchedule(t *testing.T) {
	t.Parallel()
	held := heldBackoff(PassRetry)
	want := []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second,
		4 * time.Second, 8 * time.Second, 10 * time.Second, 10 * time.Second}
	got := make([]time.Duration, len(want))
	for i := range got {
		got[i] = held.Next()
	}
	if !slices.Equal(got, want) {
		t.Errorf("the held passes' waits are %v, want %v", got, want)
	}
	held.Reset()
	if first := held.Next(); first != want[0] {
		t.Errorf("after a reset the wait is %v, want %v", first, want[0])
	}
}
