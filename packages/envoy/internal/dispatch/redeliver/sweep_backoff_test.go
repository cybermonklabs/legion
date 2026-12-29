package redeliver

import (
	"slices"
	"testing"
	"time"
)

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
