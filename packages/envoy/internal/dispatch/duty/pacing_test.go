package duty

import (
	"math"
	"testing"
	"time"
)

func TestPacing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		pacing  Pacing
		elapsed time.Duration
		wal     int64
		want    time.Duration
	}{
		{"duty controls", Pacing{Duty: 0.25, WALBytesPerSecond: 1 << 20}, time.Second, 0, 3 * time.Second},
		{"WAL controls", Pacing{Duty: 1, WALBytesPerSecond: 1 << 20}, time.Second, 4 << 20, 3 * time.Second},
		{"no wait", Pacing{Duty: 1, WALBytesPerSecond: 1 << 20}, time.Second, 0, 0},
		{"the least share caps the rest beside a busy log", Pacing{Duty: 0.25, LeastDuty: 0.05, WALBytesPerSecond: 1 << 20}, time.Second, 100 << 20, 19 * time.Second},
		{"the least share leaves the rest beside a quiet log", Pacing{Duty: 0.25, LeastDuty: 0.05, WALBytesPerSecond: 1 << 20}, time.Second, 10 << 20, 9 * time.Second},
		{"a busy log with no least share", Pacing{Duty: 0.25, WALBytesPerSecond: 1 << 20}, time.Second, 100 << 20, 99 * time.Second},
		{"a duty below the least share stays", Pacing{Duty: 0.01, LeastDuty: 0.05, WALBytesPerSecond: 1 << 20}, time.Second, 200 << 20, 99 * time.Second},
		{"saturates", Pacing{Duty: 0.001, WALBytesPerSecond: 1}, time.Second, math.MaxInt64, time.Duration(math.MaxInt64)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.pacing.Pause(tc.elapsed, tc.wal); got != tc.want {
				t.Fatalf("pause = %s, want %s", got, tc.want)
			}
		})
	}
}
