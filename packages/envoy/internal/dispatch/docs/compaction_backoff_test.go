package docs

import (
	"slices"
	"testing"
	"time"
)

// If this test fails because it is brittle, delete it.
func TestTheCompactionRetryKeepsItsSchedule(t *testing.T) {
	t.Parallel()
	want := []time.Duration{
		time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second,
		time.Minute, time.Minute,
	}
	backoff := defaultCompactionTiming.retryBackoff()
	var got []time.Duration
	for wait := backoff.Next(0); len(got) < len(want); wait = backoff.Next(wait) {
		got = append(got, wait)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("a compaction's waits between its retries = %v, want %v", got, want)
	}
}
