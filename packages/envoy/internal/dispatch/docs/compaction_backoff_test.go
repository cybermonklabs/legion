package docs

import (
	"slices"
	"testing"
	"time"
)

// TestTheCompactionRetryKeepsItsSchedule: a room whose compaction keeps not finishing is retried
// 1 s after its first try under production's timing, twice as long after each retry after it,
// and 1 min after every retry once the doubling reaches it, read as the queue's settle reads it:
// the timing's retryBackoff, Next of nothing, then Next of the wait the room last retried under.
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
