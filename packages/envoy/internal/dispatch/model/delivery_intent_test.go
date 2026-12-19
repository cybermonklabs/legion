package model

import (
	"testing"
	"time"
)

// An intent past its bound is settled failed with no send only where the relay never tried it,
// which first_tried_at records (TD10316f's minor finding). A try that sent and then died before
// its settle leaves attempt_count at 0, since only a settle or a recorded retry moves it, with
// first_tried_at stamped by the try's claim: given up as never tried, the listener may hold its
// copy while the attempt reads "not sent". It is tried once more instead, under the same key, and
// that try's answer settles it.
func TestAnIntentPastItsBoundGivesUpUntriedOnlyWhereNoTryWasMade(t *testing.T) {
	t.Parallel()
	tried := time.Date(2026, time.December, 18, 6, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name   string
		intent DeliveryIntent
		want   bool
	}{
		{"past its bound, never tried", DeliveryIntent{PastBound: true}, true},
		{"past its bound, tried and died before its settle", DeliveryIntent{PastBound: true, FirstTriedAt: &tried}, false},
		{"past its bound, tried and backed off", DeliveryIntent{PastBound: true, FirstTriedAt: &tried, AttemptCount: 2}, false},
		{"inside its bound, never tried", DeliveryIntent{}, false},
	} {
		if got := row.intent.GivesUpUntried(); got != row.want {
			t.Errorf("%s: GivesUpUntried() = %v, want %v", row.name, got, row.want)
		}
	}
}
