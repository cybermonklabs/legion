package delivery

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
)

func TestTheDeliveryRetriesKeepTheirSchedules(t *testing.T) {
	t.Parallel()
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	intake := &CIIntake{tuning: newCIIntakeTuning()}
	owedEvery := func(tick time.Duration) func(int) time.Duration {
		r := (&Reconcile{}).TickEvery(tick)
		return func(attempt int) time.Duration { return r.owedBackoff(int64(attempt)) }
	}
	taken := func(backoff *duty.Backoff) func(int) time.Duration {
		return func(int) time.Duration { return backoff.Next() }
	}
	for _, row := range []struct {
		name  string
		waits func(attempt int) time.Duration
		want  []time.Duration
	}{
		{
			name: "a CI intake that keeps failing",
			waits: func(int) time.Duration {
				intake.pause(ended)
				return intake.backoff
			},
			want: []time.Duration{
				time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second,
			},
		},
		{
			name:  "a delivery still owed",
			waits: owedEvery(0),
			want:  []time.Duration{10 * time.Minute, 20 * time.Minute, 40 * time.Minute, time.Hour, time.Hour},
		},
		{
			name:  "a delivery still owed on a tick past half the longest wait",
			waits: owedEvery(45 * time.Minute),
			want:  []time.Duration{time.Hour, time.Hour},
		},
		{
			name:  "a step of a take-over",
			waits: takeOverBackoff.Ceiling,
			want:  []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second, 2 * time.Second},
		},
		{
			name:  "a CI record watch that is not attached",
			waits: taken(recordWatchBackoff()),
			want: []time.Duration{
				time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second,
			},
		},
		{
			name:  "a mark of the issues with an open head",
			waits: taken(markOpenHeadsBackoff()),
			want: []time.Duration{
				time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second,
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var got []time.Duration
			for attempt := 1; len(got) < len(row.want); attempt++ {
				got = append(got, row.waits(attempt))
			}
			if !slices.Equal(got, row.want) {
				t.Fatalf("the waits after failures in a row = %v, want %v", got, row.want)
			}
		})
	}
}
