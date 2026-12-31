//go:build testhooks

package going_test

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apptest"
)

func composedWritesAtV1(t *testing.T) (map[string]string, []core.Route) {
	t.Helper()
	server := apptest.New(t, apptest.WithoutTestHooks())
	routes := make([]core.Route, len(server.Composed))
	writes := map[string]string{}
	for index, route := range server.Composed {
		routes[index] = route.Route
		if route.Method() != http.MethodGet && strings.HasPrefix(route.Pattern(), "/api/v1/") {
			writes[route.Key()] = GoingExempt(route.Route)
		}
	}
	return writes, routes
}

// TestEveryGoingWriteIsBoundOrExcluded holds the going catalogue's /api/v1 table to the writes of
// the composed server, every module's: each write is bound by a tool row or states on its
// declaration why the catalogue leaves it out (GoingExempt), and never both; no tool row names a
// route the server does not serve; and no row binds a tool the catalogue leaves out on purpose,
// whose exclusion stands.
func TestEveryGoingWriteIsBoundOrExcluded(t *testing.T) {
	t.Parallel()
	writes, routes := composedWritesAtV1(t)
	bound, unresolved := GoingBoundWrites(routes)
	for _, tool := range unresolved {
		t.Errorf("%s binds a row to a route the composed server does not serve at /api/v1", tool)
	}
	leftOut := GoingToolsLeftOut()
	for _, route := range slices.Sorted(maps.Keys(bound)) {
		for _, tool := range bound[route] {
			if slices.Contains(leftOut, tool) {
				t.Errorf("%s binds %s, and the catalogue leaves the tool out", tool, route)
			}
		}
	}
	for _, write := range slices.Sorted(maps.Keys(writes)) {
		tools, isBound := bound[write]
		switch exempt := writes[write]; {
		case !isBound && exempt == "":
			t.Errorf("%s is a write no tool row binds, and its declaration states no going exemption", write)
		case isBound && exempt != "":
			t.Errorf("%s is bound by %s, and its declaration states the going exemption %q", write, strings.Join(tools, ", "), exempt)
		}
	}
}
