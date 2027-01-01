//go:build testhooks

package memorybudget

import (
	"strconv"
	"testing"
)

func TestATestLimitWinsOverTheGoLimitAndTheCgroups(t *testing.T) {
	const limit = 24 << 30
	t.Setenv(LimitEnv, strconv.FormatInt(limit, 10))
	if got := Limit(); got != limit {
		t.Errorf("Limit() with %s=%d is %d", LimitEnv, int64(limit), got)
	}
}

func TestATestLimitThatIsNoPositiveNumberStopsTheProcess(t *testing.T) {
	for _, tc := range []struct{ name, raw string }{
		{"empty", ""},
		{"not a number", "lots"},
		{"zero", "0"},
		{"negative", "-1"},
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
