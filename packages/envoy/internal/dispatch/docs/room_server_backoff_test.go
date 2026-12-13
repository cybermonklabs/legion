package docs

import (
	"slices"
	"testing"
	"time"
)

// TestARoomInUseCloseRetryKeepsItsSchedule: a close that keeps finding a caller inside its room
// (closeWhenFree) waits 1 ms before its second try, twice as long before each try after it, and
// 50 ms before every try once the doubling reaches it, read as closeWhenFree reads it:
// roomInUseBackoff's Next of nothing, then Next of the wait it last used.
func TestARoomInUseCloseRetryKeepsItsSchedule(t *testing.T) {
	t.Parallel()
	want := []time.Duration{
		time.Millisecond, 2 * time.Millisecond, 4 * time.Millisecond, 8 * time.Millisecond, 16 * time.Millisecond,
		32 * time.Millisecond, 50 * time.Millisecond, 50 * time.Millisecond,
	}
	var got []time.Duration
	for wait := roomInUseBackoff.Next(0); len(got) < len(want); wait = roomInUseBackoff.Next(wait) {
		got = append(got, wait)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("a close's waits between its tries of a room in use = %v, want %v", got, want)
	}
}
