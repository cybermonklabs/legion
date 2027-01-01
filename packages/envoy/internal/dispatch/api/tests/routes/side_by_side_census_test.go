//go:build testhooks

package routes_test

import (
	"bytes"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

// The guards over a whole run, such as the content-write census, judge a test run. A side of a
// side-by-side run is none, so its binary exits on its own test's result.
func TestTheGuardsOverARunFailATestRunAndNoSideOfAComparison(t *testing.T) {
	t.Parallel()
	var judged bytes.Buffer
	guards := apitest.ContentWriteVerdict(&judged, apitest.ContentWriteCensus{Declared: 3, Requested: 5, Answered: 5})
	if guards != 1 || judged.Len() == 0 {
		t.Fatalf("a run whose recorder saw no document write: exit %d, wrote %q, want 1 and the reason", guards, judged.String())
	}
	for _, tc := range []struct {
		name       string
		ran        int
		sideBySide bool
		want       int
	}{
		{"a test run that passes", 0, false, 1},
		{"a side whose test passes", 0, true, 0},
		{"a side whose test fails", 1, true, 1},
	} {
		if code := apitest.GuardedCode(tc.ran, guards, tc.sideBySide); code != tc.want {
			t.Errorf("%s: exit %d, want %d", tc.name, code, tc.want)
		}
	}
}
