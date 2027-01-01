package cireconcile

import (
	"slices"
	"testing"
	"time"
)

func TestTheVerifyRetriesKeepTheirSchedule(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		waits   func(attempt int) time.Duration
		want    []time.Duration
		meaning string
	}{
		{
			name:    "a failed verify read",
			waits:   verifyBackoff.Ceiling,
			want:    []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 8 * time.Minute},
			meaning: "the verify loop's waits after failed answers in a row",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var got []time.Duration
			for attempt := 1; len(got) < len(row.want); attempt++ {
				got = append(got, row.waits(attempt))
			}
			if !slices.Equal(got, row.want) {
				t.Fatalf("%s = %v, want %v", row.meaning, got, row.want)
			}
		})
	}
}
