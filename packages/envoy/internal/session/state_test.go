package session

import (
	"testing"
	"time"
)

func TestStateOfAtItsBoundaries(t *testing.T) {
	t.Parallel()
	const (
		live    = 5 * time.Minute
		horizon = time.Hour
	)
	now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		age  time.Duration
		want State
	}{
		{"just inside the live window", live - time.Millisecond, Live},
		{"exactly the live window", live, Live},
		{"just past the live window", live + time.Millisecond, Unresponsive},
		{"inside the gone horizon", horizon - time.Minute, Unresponsive},
		{"exactly the gone horizon", horizon, Unresponsive},
		{"just past the gone horizon", horizon + time.Millisecond, Gone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			entry := SessionEntry{Port: 1, UpdatedAt: now.Add(-tc.age).UnixMilli()}
			if got := StateOf(entry, now, live, horizon); got != tc.want {
				t.Fatalf("StateOf(a record %v old) = %s, want %s", tc.age, got, tc.want)
			}
		})
	}
}

func TestStateOfARecordWithNoRegistrationTimeIsGone(t *testing.T) {
	t.Parallel()
	if got := StateOf(SessionEntry{Port: 1}, time.Now(), LiveWindow, GoneHorizon); got != Gone {
		t.Fatalf("StateOf(a record with no updated_at) = %s, want %s", got, Gone)
	}
}
