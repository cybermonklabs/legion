//go:build testhooks

package routes_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestWholeDurationUnits(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name      string
		duration  time.Duration
		want      int
		wantPanic bool
	}{
		{name: "whole minutes", duration: 2 * time.Minute, want: 2},
		{name: "fractional minutes", duration: 90 * time.Second, wantPanic: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if tt.wantPanic {
				defer func() {
					if recover() == nil {
						t.Error("wholeDurationUnits did not panic for a fractional unit")
					}
				}()
			}
			if got := core.WholeDurationUnitsForTest(tt.duration, time.Minute); !tt.wantPanic && got != tt.want {
				t.Errorf("wholeDurationUnits(%s, %s) = %d, want %d", tt.duration, time.Minute, got, tt.want)
			}
		})
	}
}

func TestRouteIndexListsEveryRouteSortedByPathThenMethod(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	api.Register(mux, t.Context(), core.Deps{AgentTokens: apitest.SharedAgentTokens(t, "agent-token")})

	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status %d: %s", response.Code, response.Body.String())
	}
	index := apitest.DecodeBody[api.RouteIndexForTest](t, response)
	if index.Docs != "skills/using-dispatch/SKILL.md" {
		t.Fatalf("docs = %q", index.Docs)
	}
	if !sort.SliceIsSorted(index.Routes, func(left, right int) bool {
		if index.Routes[left].Path != index.Routes[right].Path {
			return index.Routes[left].Path < index.Routes[right].Path
		}
		return index.Routes[left].Method < index.Routes[right].Method
	}) {
		t.Fatalf("routes are not sorted by path then method: %+v", index.Routes)
	}
	found := false
	for _, entry := range index.Routes {
		if entry.Method == http.MethodGet && entry.Path == "/api/v1/issues/{key}" {
			found = true
			if entry.Auth != "any" {
				t.Fatalf("GET /api/v1/issues/{key} auth = %q, want any", entry.Auth)
			}
			if entry.Description == "" {
				t.Fatal("GET /api/v1/issues/{key} has no description")
			}
		}
	}
	if !found {
		t.Fatalf("GET /api/v1/issues/{key} missing from the index: %+v", index.Routes)
	}
}

func requireRouteNames(t *testing.T, what string, got map[string]bool, want []string) {
	t.Helper()
	wanted := make(map[string]bool, len(want))
	for _, name := range want {
		wanted[name] = true
		if !got[name] {
			t.Errorf("%s: no %s", what, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(got)) {
		if !wanted[name] {
			t.Errorf("%s: %s, which the list does not name", what, name)
		}
	}
}

// TestEveryIDRouteIsNamed: the walk that refuses a table whose {id} or {block_id} routes do not
// say what that id names runs over a fixture holding a route that states no ID, one that resolves
// nothing and says why not at once, one that resolves an id without naming that 404, and one that
// states an ID with no id to name, and fails on each.
func TestEveryIDRouteIsNamed(t *testing.T) {
	t.Parallel()
	withID := func(pattern string, entry *core.IdRouteForTest) core.ApiRouteForTest {
		return *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: pattern, Caller: core.CallerRuleForTest{Kind: core.CallerSignedInForTest}, IDs: entry}})
	}

	t.Run("a route that states no ID fails this walk", func(t *testing.T) {
		undecided := api.UndecidedIDRoutesForTest([]core.ApiRouteForTest{withID("/api/v1/widgets", nil), withID("/api/v1/widgets/{id}", nil)})
		if len(undecided) != 1 || !strings.HasPrefix(undecided[0], "GET /api/v1/widgets/{id}:") {
			t.Fatalf("the walk answered %q, want the unnamed id route named and the other left alone", undecided)
		}
	})

	t.Run("a row that resolves nothing and gives no reason fails it too", func(t *testing.T) {
		undecided := api.UndecidedIDRoutesForTest([]core.ApiRouteForTest{withID("/api/v1/widgets/{block_id}", &core.IdRouteForTest{})})
		if len(undecided) != 1 || !strings.Contains(undecided[0], "gives no reason") {
			t.Fatalf("the walk answered %q, want the reasonless row named", undecided)
		}
	})

	t.Run("a row that resolves a kind and gives a reason fails it too", func(t *testing.T) {
		undecided := api.UndecidedIDRoutesForTest([]core.ApiRouteForTest{
			withID("/api/v1/widgets/{id}", &core.IdRouteForTest{Kind: "ask", NotFound: apicode.NotFound, Reason: "and also not"}),
		})
		if len(undecided) != 1 || !strings.Contains(undecided[0], "a reason not to") {
			t.Fatalf("the walk answered %q, want the contradictory row named", undecided)
		}
	})

	t.Run("a row that resolves an id and names no 404 of its own fails it too", func(t *testing.T) {
		undecided := api.UndecidedIDRoutesForTest([]core.ApiRouteForTest{withID("/api/v1/widgets/{id}", &core.IdRouteForTest{Kind: "ask"})})
		if len(undecided) != 1 || !strings.Contains(undecided[0], "what 404 the route answers") {
			t.Fatalf("the walk answered %q, want the row with no not-found answer named", undecided)
		}
	})

	t.Run("a row that resolves a block and names no 404 for it fails it too", func(t *testing.T) {
		undecided := api.UndecidedIDRoutesForTest([]core.ApiRouteForTest{
			withID("/api/v1/widgets/{id}/blocks/{block_id}", &core.IdRouteForTest{Kind: "artifact", NotFound: apicode.ArtifactNotFound, Blocks: true}),
		})
		if len(undecided) != 1 || !strings.Contains(undecided[0], "the document does not hold") {
			t.Fatalf("the walk answered %q, want the row with no block not-found answer named", undecided)
		}
	})

	t.Run("a row that resolves nothing names only a 404 that it declares", func(t *testing.T) {
		undeclared := withID("/api/v2/widgets/{id}", &core.IdRouteForTest{Reason: "a widget id", NotFound: apicode.NotFound})
		declared := withID("/api/v2/gadgets/{id}", &core.IdRouteForTest{Reason: "a gadget id", NotFound: apicode.NotFound})
		declared.Refusals = []apicode.Refusal{{Code: apicode.NotFound}}
		undecided := api.UndecidedIDRoutesForTest([]core.ApiRouteForTest{undeclared, declared})
		if len(undecided) != 1 || !strings.Contains(undecided[0], "/widgets/{id}: its ID resolves nothing there and names a not-found answer that the route does not declare") {
			t.Fatalf("the walk answered %q, want the row that does not declare its not-found answer, alone", undecided)
		}
	})

	t.Run("a route with no id that states an ID fails it too", func(t *testing.T) {
		undecided := api.UndecidedIDRoutesForTest([]core.ApiRouteForTest{withID("/api/v1/widgets", &core.IdRouteForTest{Reason: "a widget id"})})
		if len(undecided) != 1 || !strings.Contains(undecided[0], "its pattern carries no id") {
			t.Fatalf("the walk answered %q, want the route with no id to name named", undecided)
		}
	})
}
