package duty_test

import (
	"math"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
)

func TestFillPacingWaitsForItsShareOfTimeAndItsLogRate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		pacing  duty.FillPacing
		elapsed time.Duration
		wal     int64
		want    time.Duration
	}{
		{"duty controls", duty.FillPacing{Duty: 0.25, WALBytesPerSecond: 1 << 20}, time.Second, 0, 3 * time.Second},
		{"WAL controls", duty.FillPacing{Duty: 1, WALBytesPerSecond: 1 << 20}, time.Second, 4 << 20, 3 * time.Second},
		{"no wait", duty.FillPacing{Duty: 1, WALBytesPerSecond: 1 << 20}, time.Second, 0, 0},
		{"saturates", duty.FillPacing{Duty: 0.001, WALBytesPerSecond: 1}, time.Second, math.MaxInt64, time.Duration(math.MaxInt64)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.pacing.Pause(tc.elapsed, tc.wal); got != tc.want {
				t.Fatalf("pause = %s, want %s", got, tc.want)
			}
		})
	}
}
