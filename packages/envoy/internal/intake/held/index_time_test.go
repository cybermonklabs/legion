package held

import (
	"math"
	"slices"
	"testing"
	"time"
)

func TestCompactDueTimesKeepTheEntireGobRange(t *testing.T) {
	t.Parallel()
	minimum, maximum := int64(math.MinInt64), int64(math.MaxInt64)
	// Shift at runtime: these are legitimate modulo epoch conversions, not
	// out-of-range integer constants. Gob itself verifies each time below.
	times := []time.Time{
		time.Time{},
		time.Date(1000, 1, 1, 0, 0, 0, 1, time.UTC),
		time.Date(2500, 1, 1, 0, 0, 0, 1, time.UTC),
		time.Date(2500, 1, 1, 0, 0, 0, 2, time.UTC),
		time.Unix(minimum-unixEpochSeconds, 0).UTC(),
		time.Unix(minimum-unixEpochSeconds, 1).UTC(),
		time.Unix(maximum-unixEpochSeconds, 999999998).UTC(),
		time.Unix(maximum-unixEpochSeconds, 999999999).UTC(),
	}
	for _, original := range times {
		data, err := original.MarshalBinary()
		if err != nil {
			t.Fatalf("the case is not a gob-compatible time: %v", err)
		}
		var durable time.Time
		if err := durable.UnmarshalBinary(data); err != nil {
			t.Fatal(err)
		}
		if !durable.Equal(original) || !exact(durable).time().Equal(original) {
			t.Fatalf("compact time did not recover the complete durable instant: %v", original)
		}
	}
	slices.SortFunc(times, func(a, b time.Time) int { return a.Compare(b) })
	for i := 1; i < len(times); i++ {
		if !times[i-1].Before(times[i]) || !exact(times[i-1]).before(exact(times[i])) {
			t.Fatalf("distinct durable instants collapsed or changed order: %v, %v", times[i-1], times[i])
		}
	}
}
