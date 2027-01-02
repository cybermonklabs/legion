//go:build testhooks

package routes_test

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

func theGoingTableHoldsOnlyRowsItCanCall(t *testing.T, routes []core.ApiRouteForTest) {
	v2 := goingtools.WritesV2()
	if _, err := going.BuildGoingCatalogueWithForTest(routes, v2); err != nil {
		t.Fatalf("build the /api/v2 catalogue of the served table: %v", err)
	}

	if unserved := going.UnservedTools(routes, v2); len(unserved) != 0 {
		t.Errorf("the served table leaves out addresses of the tools: %q", unserved)
	}
	outside := slices.DeleteFunc(slices.Clone(routes), func(route core.ApiRouteForTest) bool {
		return route.Method != http.MethodPost || strings.HasPrefix(route.Pattern, "/api/v2/") || strings.Contains(route.Pattern, "{")
	})
	if len(outside) == 0 {
		t.Error("the served table has no POST outside /api/v2 for a tool to call")
	}
	for _, route := range outside {
		elsewhere := route.Pattern
		t.Run("a tool that also calls "+elsewhere+" stays out and is named", func(t *testing.T) {
			table := maps.Clone(v2)
			table["dispatch_whoami"] = []goingtools.Route{
				{Method: http.MethodPost, Pattern: "/api/v2/projects", Path: map[string]string{}},
				{Method: http.MethodPost, Pattern: elsewhere, Path: map[string]string{}},
			}
			catalogue, err := going.BuildGoingCatalogueWithForTest(routes, table)
			if err != nil {
				t.Fatalf("build the catalogue of a table with an address that /api/v2 does not serve: %v", err)
			}
			if _, held := catalogue.Lookup("dispatch_whoami"); held || len(catalogue.Actions()) != len(v2) {
				t.Errorf("the catalogue holds dispatch_whoami: %t, and %d tools, want the other %d alone", held, len(catalogue.Actions()), len(v2))
			}
			want := []string{"the tool dispatch_whoami calls POST " + elsewhere + ", which no module serves under /api/v2"}
			if unserved := going.UnservedTools(routes, table); !slices.Equal(unserved, want) {
				t.Errorf("the addresses that are not served are %q, want %q", unserved, want)
			}
		})
	}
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
