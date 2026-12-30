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

// TestJudgeACheckInGivesTheNextDueOnlyWhileItRuns holds Judge to MarkOf at the row's next due time,
// one interval of the row after its anchor, and to giving that time only while the check-in is
// active and its issue open.
func TestJudgeACheckInGivesTheNextDueOnlyWhileItRuns(t *testing.T) {
	t.Parallel()
	anchor := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	due := anchor.Add(4 * time.Hour)
	silent := anchor.Add(-time.Hour)
	row := func(state string, open bool) checkins.Row {
		return checkins.Row{ID: "c", State: state, AnchorAt: anchor, IntervalHours: 4, IssueOpen: open}
	}
	cases := []struct {
		name     string
		row      checkins.Row
		silent   *time.Time
		now      time.Time
		wantMark checkins.Mark
		wantNext *time.Time
	}{
		{"an active check-in with no answer", row("active", true), &silent, anchor.Add(time.Hour), checkins.Mark{Kind: "silent", Since: &silent}, &due},
		{"an active check-in past its due time", row("active", true), nil, due.Add(11 * time.Minute), checkins.Mark{Kind: "not_reminded", Since: &due}, &due},
		{"an active check-in with nothing to mark", row("active", true), nil, anchor.Add(time.Hour), checkins.Mark{}, &due},
		{"a paused check-in", row("paused", true), &silent, due.Add(time.Hour), checkins.Mark{Kind: "paused"}, nil},
		{"a check-in of a closed issue", row("active", false), &silent, due.Add(time.Hour), checkins.Mark{}, nil},
		{"a removed check-in", row("removed", true), &silent, due.Add(time.Hour), checkins.Mark{}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mark, next := checkins.Judge(tc.row, tc.silent, tc.now)
			if mark.Kind != tc.wantMark.Kind || (mark.Since == nil) != (tc.wantMark.Since == nil) || mark.Since != nil && !mark.Since.Equal(*tc.wantMark.Since) {
				t.Errorf("Judge's mark = %+v, want %+v", mark, tc.wantMark)
			}
			if (next == nil) != (tc.wantNext == nil) || next != nil && !next.Equal(*tc.wantNext) {
				t.Errorf("Judge's next due time = %v, want %v", next, tc.wantNext)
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
