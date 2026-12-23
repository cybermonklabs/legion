package textversions

import (
	"slices"
	"testing"
	"time"
)

// If this test fails because it is brittle, delete it.
func TestTheFillsFailureAndRereadWaitsKeepTheirSchedules(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		waits   func(previous time.Duration) time.Duration
		want    []time.Duration
		meaning string
	}{
		{
			name:  "a failed pass",
			waits: failRetryBackoff.Next,
			want: []time.Duration{
				time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second,
				32 * time.Second, time.Minute, time.Minute,
			},
			meaning: "a fill's waits after passes that failed",
		},
		{
			name:    "a horizon held below",
			waits:   rereadBackoff.Next,
			want:    []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 8 * time.Second},
			meaning: "a fill's waits before it reads a held horizon again",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var got []time.Duration
			for wait := row.waits(0); len(got) < len(row.want); wait = row.waits(wait) {
				got = append(got, wait)
			}
			if !slices.Equal(got, row.want) {
				t.Fatalf("%s = %v, want %v", row.meaning, got, row.want)
			}
		})
	}
}
