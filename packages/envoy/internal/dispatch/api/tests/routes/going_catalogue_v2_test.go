//go:build testhooks

package routes_test

import (
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingtools"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/toolspec"
)

func theGoingTableHoldsOnlyRowsItCanCall(t *testing.T, routes []core.ApiRouteForTest) {
	v2 := goingtools.WritesV2()
	if _, err := going.BuildGoingCatalogueWithForTest(routes, v2); err != nil {
		t.Fatalf("build the /api/v2 catalogue of the served table: %v", err)
	}

	t.Run("a v2 row naming a route of /api/v1 fails the build", func(t *testing.T) {
		table := maps.Clone(v2)
		table["dispatch_whoami"] = []goingtools.Route{{Method: http.MethodPost, Pattern: "/api/v1/projects", Path: map[string]string{}}}
		_, err := going.BuildGoingCatalogueWithForTest(routes, table)
		if err == nil || !strings.Contains(err.Error(), "dispatch_whoami: POST /api/v1/projects is no row of the route table") {
			t.Fatalf("the build answered %v, want the v1 row named as no row of the /api/v2 table", err)
		}
	})
	t.Run("a fixed body member the tool takes as an argument fails the build", func(t *testing.T) {
		tools := []toolspec.DispatchTool{{Name: "dispatch_paint", Arguments: []toolspec.ToolField{{Name: "state"}}}}
		table := map[string][]goingtools.Route{"dispatch_paint": {{
			Method: http.MethodPost, Pattern: "/api/v2/projects", Path: map[string]string{}, State: goingtools.StateResolved,
		}}}
		_, err := going.BuildGoingCatalogueOfForTest(tools, routes, table)
		if err == nil || !strings.Contains(err.Error(), `dispatch_paint: POST /api/v2/projects fixes the body member "state", which is an argument of the tool`) {
			t.Fatalf("the build answered %v, want the fixed member refused", err)
		}
	})
	t.Run("an argument sent as a list at no member fails the build", func(t *testing.T) {
		table := maps.Clone(v2)
		table["dispatch_search"] = []goingtools.Route{{
			Method: http.MethodPost, Pattern: "/api/v2/projects", Path: map[string]string{},
			Members: map[string]goingtools.Member{"query": {List: true, Unsent: "the route takes no query"}},
		}}
		_, err := going.BuildGoingCatalogueWithForTest(routes, table)
		if err == nil || !strings.Contains(err.Error(), `dispatch_search: POST /api/v2/projects says of "query"`) {
			t.Fatalf("the build answered %v, want the list sent at no member refused", err)
		}
	})
}
