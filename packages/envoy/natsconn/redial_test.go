package natsconn_test

import (
	"math"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/natsconn"
)

func TestPromptRedialWaitsDoubleFromAQuarterSecondToTheCap(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		pass     int
		low, top time.Duration
	}{
		{1, 0, 50 * time.Millisecond},
		{2, 125 * time.Millisecond, 250 * time.Millisecond},
		{3, 250 * time.Millisecond, 500 * time.Millisecond},
		{4, 500 * time.Millisecond, time.Second},
		{5, time.Second, 2 * time.Second},
		{6, time.Second, 2 * time.Second},
		{7, time.Second, 2 * time.Second},
		{64, time.Second, 2 * time.Second},
		{math.MaxInt, time.Second, 2 * time.Second},
	} {
		var width int64
		lowest := natsconn.PromptRedialWait(row.pass, func(n int64) int64 { width = n; return 0 })
		highest := natsconn.PromptRedialWait(row.pass, func(n int64) int64 { return n - 1 })
		if lowest != row.low || highest != row.top-1 || time.Duration(width) != row.top-row.low {
			t.Errorf("pass %d waits [%s, %s] drawn over %s, want [%s, %s) drawn over %s",
				row.pass, lowest, highest, time.Duration(width), row.low, row.top, row.top-row.low)
		}
	}
}
