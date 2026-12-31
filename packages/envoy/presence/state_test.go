package presence_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

func TestStateAtFollowsTheNewestRecordsAge(t *testing.T) {
	t.Parallel()
	stored := time.Date(2026, 12, 27, 12, 0, 0, 123456789, time.UTC)
	hourOlder := stored.Add(-time.Hour)
	for _, tc := range []struct {
		name     string
		storedAt []time.Time
		age      time.Duration
		want     session.State
	}{
		{"300 seconds", []time.Time{stored}, 300 * time.Second, session.Live},
		{"a nanosecond past 300 seconds", []time.Time{stored}, 300*time.Second + time.Nanosecond, session.Unresponsive},
		{"301 seconds", []time.Time{stored}, 301 * time.Second, session.Unresponsive},
		{"3,600 seconds", []time.Time{stored}, 3600 * time.Second, session.Unresponsive},
		{"a nanosecond past 3,600 seconds", []time.Time{stored}, 3600*time.Second + time.Nanosecond, session.Gone},
		{"3,601 seconds", []time.Time{stored}, 3601 * time.Second, session.Gone},
		{"an older record before the newest", []time.Time{hourOlder, stored}, 300 * time.Second, session.Live},
		{"an older record after the newest", []time.Time{stored, hourOlder}, 300 * time.Second, session.Live},
		{"a stored time ahead of the caller's clock", []time.Time{stored}, -time.Second, session.Live},
		{"no record", nil, 0, session.Gone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			held := presence.SessionPresence{SessionID: "ses_a", Present: len(tc.storedAt) > 0}
			for _, at := range tc.storedAt {
				held.Entries = append(held.Entries, presence.PresenceEntry{StoredAt: at})
			}
			require.Equal(t, tc.want, held.StateAt(stored.Add(tc.age)))
		})
	}
}
