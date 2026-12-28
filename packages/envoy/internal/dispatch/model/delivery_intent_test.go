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
