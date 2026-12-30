package model

import (
	"testing"
	"time"
)

// An expired intent must stop without a send whether or not an earlier relay tried it.
func TestAnIntentPastItsBoundGivesUpWhetherTriedOrNot(t *testing.T) {
	t.Parallel()
	tried := time.Now()
	for _, row := range []struct {
		name   string
		intent DeliveryIntent
		want   bool
	}{
		{"past its bound, never tried", DeliveryIntent{PastBound: true}, true},
		{"past its bound, tried and died before its settle", DeliveryIntent{PastBound: true, FirstTriedAt: &tried}, true},
		{"past its bound, tried and backed off", DeliveryIntent{PastBound: true, FirstTriedAt: &tried, AttemptCount: 2}, true},
		{"inside its bound, never tried", DeliveryIntent{}, false},
		{"inside its bound, tried", DeliveryIntent{FirstTriedAt: &tried}, false},
	} {
		if got := row.intent.GivesUp(); got != row.want {
			t.Errorf("%s: GivesUp() = %v, want %v", row.name, got, row.want)
		}
	}
}

// The time of a wait for a missing answer is in no intent's age, and a wait for one post alone pauses no other.
func TestAWaitForAMissingAnswerIsInNoIntentsAge(t *testing.T) {
	t.Parallel()
	written := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	after := func(hours int) *time.Time {
		at := written.Add(time.Duration(hours) * time.Hour)
		return &at
	}
	for _, row := range []struct {
		name   string
		intent DeliveryIntent
		age    time.Duration
		pauses bool
	}{
		{"never waited", DeliveryIntent{CreatedAt: written}, 100 * time.Hour, false},
		{"waits since its second hour", DeliveryIntent{CreatedAt: written, UnansweredSince: after(2)}, 2 * time.Hour, true},
		{"waited for 90 hours", DeliveryIntent{CreatedAt: written, RetryFrom: after(90)}, 10 * time.Hour, false},
		{"waited for 90 hours and waits again", DeliveryIntent{CreatedAt: written, RetryFrom: after(90), UnansweredSince: after(95)}, 5 * time.Hour, true},
		{"waits for this post alone", DeliveryIntent{CreatedAt: written, UnansweredSince: after(2), Undecided: true}, 2 * time.Hour, false},
	} {
		if got := row.intent.RetryAge(*after(100)); got != row.age {
			t.Errorf("%s: RetryAge after 100 hours = %s, want %s", row.name, got, row.age)
		}
		if got := row.intent.PausesLane(); got != row.pauses {
			t.Errorf("%s: PausesLane() = %v, want %v", row.name, got, row.pauses)
		}
	}
}
