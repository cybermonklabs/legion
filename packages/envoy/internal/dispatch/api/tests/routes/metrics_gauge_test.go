//go:build testhooks

package routes_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

func gaugeOf(t *testing.T, registry *metrics.Registry, name, labels string) (int64, bool) {
	t.Helper()
	for line := range strings.SplitSeq(string(registry.Text(name)), "\n") {
		value, found := strings.CutPrefix(line, name+labels+" ")
		if !found {
			continue
		}
		read, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			t.Fatalf("the value of %q: %v", line, err)
		}
		return read, true
	}
	return 0, false
}
