package redeliver

import (
	"slices"
	"testing"
	"time"
)

// TestARedeliveryRequestsBackoffKeepsItsSchedule: a delivery GitHub keeps failing waits 2 minutes
// after its first redelivery request, twice as long after each request after it, and an hour after
// every request once the doubling reaches it, read as decide reads it: requestBackoff's Ceiling of
// the requests made, from the first.
func TestARedeliveryRequestsBackoffKeepsItsSchedule(t *testing.T) {
	t.Parallel()
	want := []time.Duration{
		2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute,
		time.Hour, time.Hour,
	}
	var got []time.Duration
	for requests := 1; len(got) < len(want); requests++ {
		got = append(got, requestBackoff.Ceiling(requests))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("a delivery's pauses between its redelivery requests = %v, want %v", got, want)
	}
}
