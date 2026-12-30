package checkins_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/checkins"
)

func TestMarkOf(t *testing.T) {
	t.Parallel()
	due := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	silent := due.Add(-90 * time.Minute)
	cases := []struct {
		name        string
		state       string
		open        bool
		silentSince *time.Time
		now         time.Time
		want        checkins.Mark
	}{
		{"a paused check-in", "paused", true, &silent, due.Add(time.Hour), checkins.Mark{Kind: "paused"}},
		{"a check-in of a closed issue", "active", false, &silent, due.Add(time.Hour), checkins.Mark{}},
		{"nine minutes 59 after the due time", "active", true, nil, due.Add(9*time.Minute + 59*time.Second), checkins.Mark{}},
		{"ten minutes after the due time", "active", true, nil, due.Add(10 * time.Minute), checkins.Mark{}},
		{"ten minutes 1 after the due time", "active", true, nil, due.Add(10*time.Minute + time.Second), checkins.Mark{Kind: "not_reminded", Since: &due}},
		{"not reminded wins over silent", "active", true, &silent, due.Add(11 * time.Minute), checkins.Mark{Kind: "not_reminded", Since: &due}},
		{"a reminder with no answer", "active", true, &silent, due.Add(-time.Minute), checkins.Mark{Kind: "silent", Since: &silent}},
		{"nothing to mark", "active", true, nil, due.Add(-time.Minute), checkins.Mark{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := checkins.MarkOf(tc.state, tc.open, due, tc.silentSince, tc.now)
			if got.Kind != tc.want.Kind || (got.Since == nil) != (tc.want.Since == nil) || got.Since != nil && !got.Since.Equal(*tc.want.Since) {
				t.Errorf("MarkOf = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestNextDueAddsTheInterval(t *testing.T) {
	t.Parallel()
	anchor := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	for _, hours := range checkins.Intervals {
		if got, want := checkins.NextDue(anchor, hours), anchor.Add(time.Duration(hours)*time.Hour); !got.Equal(want) {
			t.Errorf("NextDue(%s, %d) = %s, want %s", anchor, hours, got, want)
		}
	}
}
