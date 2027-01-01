//go:build testhooks

package access_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func oneRouteLine(t *testing.T, logged *apitest.LogBuffer, method, route string) string {
	t.Helper()
	named := apitest.RouteLines(t, logged, method, route)
	if len(named) != 1 {
		t.Fatalf("%d access-log lines name %s %s, want 1:\n%s",
			len(named), method, route, strings.Join(apitest.AccessLines(t, logged), "\n"))
	}
	return named[0]
}
