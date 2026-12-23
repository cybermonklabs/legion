package legion

import (
	"slices"
	"testing"
	"time"
)

// If this test fails because it is brittle, delete it.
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
