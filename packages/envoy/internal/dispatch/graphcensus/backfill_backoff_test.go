package graphcensus

import (
	"slices"
	"testing"
	"time"
)

// If this test fails because it is brittle, delete it.
func TestTheBackfillHorizonPollKeepsItsSchedule(t *testing.T) {
	t.Parallel()
	want := []time.Duration{
		10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond, 80 * time.Millisecond,
		160 * time.Millisecond, 250 * time.Millisecond, 250 * time.Millisecond,
	}
	var got []time.Duration
	for wait := backfillHorizonBackoff.Next(0); len(got) < len(want); wait = backfillHorizonBackoff.Next(wait) {
		got = append(got, wait)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("a backfill's waits between its readings of the event log's writers = %v, want %v", got, want)
	}
}
