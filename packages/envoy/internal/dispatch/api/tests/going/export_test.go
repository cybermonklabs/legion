//go:build testhooks

package going_test

import (
	"maps"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/going"
)

// GoingExempt is why the going catalogue leaves the route's write out, as its declaration states
// it, empty where it states none.
func GoingExempt(route core.Route) string { return core.RouteRouteForTest(&route).GoingExempt }

// GoingToolsLeftOut is each dispatch tool the catalogue leaves out on purpose (goingToolsLeftOut).
func GoingToolsLeftOut() []string {
	tools := make([]string, len(going.GoingToolsLeftOutForTest))
	for index, left := range going.GoingToolsLeftOutForTest {
		tools[index] = left.Tool
	}
	return tools
}

// GoingBoundWrites is each tool whose /api/v1 rows of the going table bind a route of routes,
// sorted, by the "<method> <pattern>" of that route at /api/v1, and each tool whose row names no
// route of routes there. Every tool of a route shared by two is kept, so a check of the tools is
// the same whatever order the table's map gives them in.
func GoingBoundWrites(routes []core.Route) (bound map[string][]string, unresolved []string) {
	served := map[core.RouteRef]core.ApiRouteForTest{}
	for _, route := range routes {
		if core.RouteRouteForTest(&route).Version == core.ApiV1ForTest {
			served[(*core.ApiRouteRefForTest(core.RouteRouteForTest(&route)))] = (*core.RouteRouteForTest(&route))
		}
	}
	bound = map[string][]string{}
	for _, tool := range slices.Sorted(maps.Keys(api.GoingToolRoutesForTest)) {
		for _, row := range api.GoingToolRoutesForTest[tool] {
			route, held := served[row.Route]
			if !held {
				unresolved = append(unresolved, tool)
				continue
			}
			if name := route.Method + " " + route.Pattern; !slices.Contains(bound[name], tool) {
				bound[name] = append(bound[name], tool)
			}
		}
	}
	return bound, unresolved
}
