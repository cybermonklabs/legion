package legion

import (
	"slices"
	"testing"
	"time"
)

// TestAnApplyRetryKeepsItsSchedule: a database step that keeps failing (untilDone) on an intake as
// NewIntake builds it waits 1 s after its first failure, twice as long after each failure after
// it, and 30 s after every failure once the doubling reaches it, read as untilDone reads it: the
// intake's applyBackoff, from its defaults applyFirstRetry and applyLastRetry, Next of nothing,
// then Next of the wait it last used.
func TestAnApplyRetryKeepsItsSchedule(t *testing.T) {
	t.Parallel()
	backoff := newIntake(nil, nil, StateReaders{}).applyBackoff()
	want := []time.Duration{
		time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second,
		30 * time.Second, 30 * time.Second,
	}
	var got []time.Duration
	for wait := backoff.Next(0); len(got) < len(want); wait = backoff.Next(wait) {
		got = append(got, wait)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("a failed database step's waits between its tries = %v, want %v", got, want)
	}
}
