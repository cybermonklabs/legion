package delivery

import (
	"slices"
	"testing"
	"time"
)

// TestATakeOverStepsRetryKeepsItsSchedule: a take-over step that keeps failing (retryHeld) waits
// 250 ms after its first failed try, twice as long after each try after it, and 2 s after every
// try once the doubling reaches it, read as retryHeld reads it: takeOverBackoff's Next of nothing,
// then Next of the wait it last used.
func TestATakeOverStepsRetryKeepsItsSchedule(t *testing.T) {
	t.Parallel()
	want := []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second, 2 * time.Second}
	var got []time.Duration
	for wait := takeOverBackoff.Next(0); len(got) < len(want); wait = takeOverBackoff.Next(wait) {
		got = append(got, wait)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("a take-over step's waits between its tries = %v, want %v", got, want)
	}
}
