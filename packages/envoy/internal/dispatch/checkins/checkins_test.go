package checkins_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/checkins"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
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
		want        model.CheckInMark
	}{
		{"a paused check-in", "paused", true, &silent, due.Add(time.Hour), model.CheckInMark{Kind: "paused"}},
		{"a check-in of a closed issue", "active", false, &silent, due.Add(time.Hour), model.CheckInMark{}},
		{"nine minutes 59 after the due time", "active", true, nil, due.Add(9*time.Minute + 59*time.Second), model.CheckInMark{}},
		{"ten minutes after the due time", "active", true, nil, due.Add(10 * time.Minute), model.CheckInMark{}},
		{"ten minutes 1 after the due time", "active", true, nil, due.Add(10*time.Minute + time.Second), model.CheckInMark{Kind: "not_reminded", Since: &due}},
		{"not reminded wins over silent", "active", true, &silent, due.Add(11 * time.Minute), model.CheckInMark{Kind: "not_reminded", Since: &due}},
		{"a reminder with no answer", "active", true, &silent, due.Add(-time.Minute), model.CheckInMark{Kind: "silent", Since: &silent}},
		{"nothing to mark", "active", true, nil, due.Add(-time.Minute), model.CheckInMark{}},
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
		wantMark model.CheckInMark
		wantNext *time.Time
	}{
		{"an active check-in with no answer", row("active", true), &silent, anchor.Add(time.Hour), model.CheckInMark{Kind: "silent", Since: &silent}, &due},
		{"an active check-in past its due time", row("active", true), nil, due.Add(11 * time.Minute), model.CheckInMark{Kind: "not_reminded", Since: &due}, &due},
		{"an active check-in with nothing to mark", row("active", true), nil, anchor.Add(time.Hour), model.CheckInMark{}, &due},
		{"a paused check-in", row("paused", true), &silent, due.Add(time.Hour), model.CheckInMark{Kind: "paused"}, nil},
		{"a check-in of a closed issue", row("active", false), &silent, due.Add(time.Hour), model.CheckInMark{}, nil},
		{"a removed check-in", row("removed", true), &silent, due.Add(time.Hour), model.CheckInMark{}, nil},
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
	for _, tc := range []struct {
		hours int
		want  time.Time
	}{
		{1, time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)},
		{2, time.Date(2026, 12, 30, 11, 0, 0, 0, time.UTC)},
		{4, time.Date(2026, 12, 30, 13, 0, 0, 0, time.UTC)},
		{12, time.Date(2026, 12, 30, 21, 0, 0, 0, time.UTC)},
		{24, time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)},
	} {
		if got := checkins.NextDue(anchor, tc.hours); !got.Equal(tc.want) {
			t.Errorf("NextDue(%s, %d) = %s, want %s", anchor, tc.hours, got, tc.want)
		}
	}
}
