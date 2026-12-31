package store

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

func TestTheMigrationLockPollKeepsItsSchedule(t *testing.T) {
	t.Parallel()
	want := []time.Duration{
		50 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond,
		800 * time.Millisecond, time.Second, time.Second,
	}
	var got []time.Duration
	for pause := migrationLockBackoff.Next(0); len(got) < len(want); pause = migrationLockBackoff.Next(pause) {
		got = append(got, pause)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("a boot's pauses between its tries for the migration key = %v, want %v", got, want)
	}
}

func TestTheIssueLastEventFillKeepsItsSchedule(t *testing.T) {
	t.Parallel()
	want := []time.Duration{
		100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond,
		1600 * time.Millisecond, 2 * time.Second, 2 * time.Second,
	}
	fill := issueLastEventIDFillInForce
	backoff := duty.Backoff{First: fill.initialWait, Max: fill.maxWait}
	var got []time.Duration
	for range want {
		got = append(got, backoff.Next())
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the fill's waits for issues that other transactions hold = %v, want %v", got, want)
	}
}
