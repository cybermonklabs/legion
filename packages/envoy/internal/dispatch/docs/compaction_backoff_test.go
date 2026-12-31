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

func TestTheRoomAndTaskProgressRetriesKeepTheirSchedules(t *testing.T) {
	t.Parallel()
	const ms = time.Millisecond
	owed := (*taskProgressTest)(nil).retryBackoffInForce()
	for _, row := range []struct {
		name  string
		waits func(attempt int) time.Duration
		want  []time.Duration
	}{
		{"a close of a room in use", roomInUseBackoff.Ceiling, []time.Duration{ms, 2 * ms, 4 * ms, 8 * ms, 16 * ms, 32 * ms, 50 * ms, 50 * ms}},
		{"a task progress pass", taskProgressPassBackoff.Ceiling, []time.Duration{200 * ms, 400 * ms, 800 * ms, time.Second, time.Second}},
		{"task progress that stays owed", func(int) time.Duration { return owed.Next() }, []time.Duration{
			time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, time.Minute, time.Minute,
		}},
	} {
		var got []time.Duration
		for attempt := range row.want {
			got = append(got, row.waits(attempt+1))
		}
		if !slices.Equal(got, row.want) {
			t.Errorf("%s waits %v between its tries, want %v", row.name, got, row.want)
		}
	}
}
