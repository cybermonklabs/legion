package delivery

import (
	"slices"
	"testing"
	"time"
)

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
