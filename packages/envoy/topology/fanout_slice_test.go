package topology_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func TestFanoutSliceOf(t *testing.T) {
	for _, tc := range []struct {
		session string
		want    int
	}{
		{"", 5},
		{"a", 4},
		{"b", 5},
		{"c", 2},
		{"hello", 3},
	} {
		if got := topology.FanoutSliceOf(tc.session); got != tc.want {
			t.Errorf("FanoutSliceOf(%q) = %d, want %d", tc.session, got, tc.want)
		}
	}
}
