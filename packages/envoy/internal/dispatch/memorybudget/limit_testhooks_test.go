//go:build testhooks

package memorybudget

import (
	"math"
	"runtime/debug"
	"strconv"
	"testing"
)

func TestATestLimitWinsOverTheGoLimitAndTheCgroups(t *testing.T) {
	const limitNoCgroupReports = 24<<30 + 1
	t.Setenv(LimitEnv, strconv.FormatInt(limitNoCgroupReports, 10))
	for _, goLimit := range []int64{math.MaxInt64, 1 << 30} {
		previous := debug.SetMemoryLimit(goLimit)
		got := Limit()
		debug.SetMemoryLimit(previous)
		if got != limitNoCgroupReports {
			t.Errorf("Limit() with %s=%d and a Go limit of %d is %d", LimitEnv, int64(limitNoCgroupReports), goLimit, got)
		}
	}
}

func TestATestLimitThatIsNoPositiveNumberStopsTheProcess(t *testing.T) {
	for _, tc := range []struct{ name, raw string }{
		{"empty", ""},
		{"not a number", "lots"},
		{"zero", "0"},
		{"negative", "-1"},
		{"a leading plus", "+5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(LimitEnv, tc.raw)
			defer func() {
				if recover() == nil {
					t.Errorf("Limit() with %s=%q returned; want a panic", LimitEnv, tc.raw)
				}
			}()
			Limit()
		})
	}
}
