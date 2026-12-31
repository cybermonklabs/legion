//go:build testhooks

package search_test

import (
	"math"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func TestMeaningVectorFillPacing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		pacing  api.FillPacing
		elapsed time.Duration
		wal     int64
		want    time.Duration
	}{
		{"duty controls", api.FillPacing{Duty: 0.25, WALBytesPerSecond: 1 << 20}, time.Second, 0, 3 * time.Second},
		{"WAL controls", api.FillPacing{Duty: 1, WALBytesPerSecond: 1 << 20}, time.Second, 4 << 20, 3 * time.Second},
		{"no wait", api.FillPacing{Duty: 1, WALBytesPerSecond: 1 << 20}, time.Second, 0, 0},
		{"saturates", api.FillPacing{Duty: 0.001, WALBytesPerSecond: 1}, time.Second, math.MaxInt64, time.Duration(math.MaxInt64)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := api.FillPacingPauseForTest(tc.pacing, tc.elapsed, tc.wal); got != tc.want {
				t.Fatalf("pause = %s, want %s", got, tc.want)
			}
		})
	}
}
