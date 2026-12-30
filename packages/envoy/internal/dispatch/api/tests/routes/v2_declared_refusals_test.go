//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func takeRoutePolicyViolations(route string) []apirefusal.Violation {
	apitest.RoutePolicyViolations.Mu.Lock()
	defer apitest.RoutePolicyViolations.Mu.Unlock()
	taken := slices.DeleteFunc(slices.Clone(apitest.RoutePolicyViolations.Recorded), func(v apirefusal.Violation) bool { return v.Route != route })
	apitest.RoutePolicyViolations.Recorded = slices.DeleteFunc(apitest.RoutePolicyViolations.Recorded, func(v apirefusal.Violation) bool { return v.Route == route })
	return taken
}

func probeRoute(t *testing.T, row core.RouteRowForTest, name string, handler http.HandlerFunc) (string, http.Handler) {
	t.Helper()
	mux := http.NewServeMux()
	served := api.RegisterForTest(mux, t.Context(), core.Deps{AgentTokens: apitest.SharedAgentTokens(t, "agent-token")})
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, served) })
	row.Versions, row.Pattern, row.Handler = core.OnlyV2ForTest, "/probe-"+name, handler
	routes := api.MountRowForTest(row)
	if len(routes) != 1 {
		t.Fatalf("a row served at /api/v2 alone is mounted %d times", len(routes))
	}
	mux.HandleFunc(routes[0].Method+" "+routes[0].Pattern, api.ServerRouteHandlerForTest(served, routes[0]))
	return routes[0].Method + " " + routes[0].Pattern, mux
}

func writesCode(code apicode.Code) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		core.WriteErrorForTest(w, r, code, "the probe's refusal")
	}
}

// A handler of a row in the problem form (RefusalProblem) that writes a code its row does not
// declare is a violation, reported with the route, the scope it wrote in and the code; and so is
// one that writes a code only a layer writes, or one the document publishes that its row's columns
// do not derive. A layer's write outside what the document names for its row is a violation too,
// and a declared code, the server's own fault and the missing store's DATABASE_UNAVAILABLE, from a
// handler or a layer, are none. The writer answers a violation as it would have answered it. A row
// in the plain form, the form every route of /api/v2 states by its module's default, is held to no
// policy: the same writes record nothing.
func TestAV2HandlerWritingAnUndeclaredCodeFails(t *testing.T) {
	t.Parallel()

	declaring := func(form core.RefusalForm) core.RouteRowForTest {
		row := testserver.MadeUpRow()
		row.Refusals = []apicode.Refusal{{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound}}
		row.RefusalForm = form
		return row
	}
	violation := func(name string, scope apirefusal.Scope, code apicode.Code) apirefusal.Violation {
		return apirefusal.Violation{Route: "GET /api/v2/probe-" + name, Scope: scope, Code: code, Detail: "the code is not declared by its route"}
	}

	t.Run("a handler's write", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name    string
			form    core.RefusalForm
			wrote   apicode.Code
			status  int
			violate bool
		}{
			{"a code the row lacks", core.RefusalProblem, apicode.NotFound, http.StatusNotFound, true},
			{"a code only a layer writes", core.RefusalProblem, apicode.InvalidQuery, http.StatusBadRequest, true},
			{"a code the document publishes and the columns do not derive", core.RefusalProblem, apicode.ResultsOnlyToken, http.StatusForbidden, true},
			{"an actor code on a row that names no writer", core.RefusalProblem, apicode.ActorSessionMismatch, http.StatusForbidden, true},
			{"the missing store", core.RefusalProblem, apicode.DatabaseUnavailable, http.StatusServiceUnavailable, false},
			{"a declared code", core.RefusalProblem, apicode.IssueNotFound, http.StatusNotFound, false},
			{"the server's own fault", core.RefusalProblem, apicode.InternalError, http.StatusInternalServerError, false},
			{"a caller's refusal", core.RefusalProblem, apicode.Unauthorized, http.StatusUnauthorized, false},
			{"a code a plain row lacks", core.RefusalPlain, apicode.NotFound, http.StatusNotFound, false},
			{"a code only a layer writes on a plain row", core.RefusalPlain, apicode.InvalidQuery, http.StatusBadRequest, false},
			{"a code a row stating no form lacks", 0, apicode.NotFound, http.StatusNotFound, false},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				name := strings.NewReplacer(" ", "-", "'", "", ",", "").Replace(row.name)
				route, mux := probeRoute(t, declaring(row.form), name, writesCode(row.wrote))
				response := apitest.TokenRequest(t, mux, http.MethodGet, "/api/v2/probe-"+name, nil, "agent-token", "")
				testserver.TakeHeldV2RefusalsOf(http.MethodGet, "/api/v2/probe-"+name)
				if response.Code != row.status {
					t.Errorf("the probe answered %d %s, want its handler's own %d: a violation changes no answer", response.Code, response.Body.String(), row.status)
				}
				got := takeRoutePolicyViolations(route)
				var want []apirefusal.Violation
				if row.violate {
					want = []apirefusal.Violation{violation(name, apirefusal.ScopeHandler, row.wrote)}
				}
				if !slices.Equal(got, want) {
					t.Errorf("the probe recorded %+v, want %+v", got, want)
				}
			})
		}
	})

	t.Run("a layer's write", func(t *testing.T) {
		t.Parallel()
		for _, layer := range []struct {
			name    string
			form    core.RefusalForm
			wrote   apicode.Code
			violate bool
		}{
			{"a code outside what the document names", core.RefusalProblem, apicode.FileStoreUnavailable, true},
			{"a code the document names", core.RefusalProblem, apicode.QueryKeyUnknown, false},
			{"a code the row declares", core.RefusalProblem, apicode.IssueNotFound, false},
			{"a code the document leaves out on purpose", core.RefusalProblem, apicode.OriginRefused, false},
			{"the missing store", core.RefusalProblem, apicode.DatabaseUnavailable, false},
			{"any code on a plain row", core.RefusalPlain, apicode.FileStoreUnavailable, false},
		} {
			t.Run(layer.name, func(t *testing.T) {
				t.Parallel()
				name := "layer-" + strings.NewReplacer(" ", "-").Replace(layer.name)
				row := declaring(layer.form)
				row.Versions, row.Pattern = core.OnlyV2ForTest, "/probe-"+name
				route := api.MountRowForTest(row)[0]
				mux := http.NewServeMux()
				mux.HandleFunc(route.Method+" "+route.Pattern, api.WithMountedRouteForTest(route, core.LoneCRWarnerForTest{}, writesCode(layer.wrote)))
				response := httptest.NewRecorder()
				mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/probe-"+name, nil))
				testserver.TakeHeldV2RefusalsOf(route.Method, route.Pattern)
				got := takeRoutePolicyViolations(route.Method + " " + route.Pattern)
				var want []apirefusal.Violation
				if layer.violate {
					want = []apirefusal.Violation{violation(name, apirefusal.ScopeLayer, layer.wrote)}
				}
				if !slices.Equal(got, want) {
					t.Errorf("the layer's write of %s recorded %+v (answered %d), want %+v", layer.wrote.Name(), got, response.Code, want)
				}
			})
		}
	})

	t.Run("a row's other mounts", func(t *testing.T) {
		t.Parallel()
		row := declaring(core.RefusalProblem)
		row.Pattern = "/probe-another-mount"
		for _, route := range api.MountRowForTest(row) {
			if route.Version == core.ApiV1ForTest && api.RouteRefusalPolicyForTest(route) != nil {
				t.Errorf("%s carries a refusal policy", route.Pattern)
			}
		}
	})

	t.Run("each violation is listed with what finds its write", func(t *testing.T) {
		t.Parallel()
		violations := []apirefusal.Violation{
			{Route: "GET /api/v2/widgets", Scope: apirefusal.ScopeHandler, Code: apicode.NotFound, Detail: "the first reason"},
			{Route: "PUT /api/v2/widgets/{id}", Scope: apirefusal.ScopeLayer, Code: apicode.FileStoreUnavailable, Detail: "the second reason"},
		}
		got := apitest.FormatRoutePolicyViolations(violations)
		lines := strings.Split(got, "\n")
		for _, violation := range violations {
			var named []string
			for _, line := range lines {
				if strings.Contains(line, violation.Route) {
					named = append(named, line)
				}
			}
			if len(named) != 1 {
				t.Errorf("the listing names %s on %d lines, want one:\n%s", violation.Route, len(named), got)
				continue
			}
			for _, part := range []string{violation.Scope.String(), violation.Code.String(), violation.Detail} {
				if !strings.Contains(named[0], part) {
					t.Errorf("the listing's line of %s lacks %q: %q", violation.Route, part, named[0])
				}
			}
		}
	})
}

// The route table refuses a row in the problem form that the rules of /api/v2 do not bind (a row
// OfINFRA979 marks), since that row has no problem document; it takes the form of the module's
// defaults, the plain one for the api module, for every route that states none, a declaration's
// test hook as well as a row, and keeps the problem form of a bound row that states it.
func TestTheRouteTableHoldsEachRowsRefusalForm(t *testing.T) {
	t.Parallel()
	bound, infra979 := testserver.MadeUpRow(), testserver.MadeUpRow()
	bound.Pattern, infra979.Pattern = "/probe-bound", "/probe-infra979"
	bound.RefusalForm, infra979.RefusalForm, infra979.OfINFRA979 = core.RefusalProblem, core.RefusalProblem, true
	plain := testserver.MadeUpRow()
	plain.Pattern = "/probe-plain"
	routes := slices.Concat(api.MountRowForTest(bound), api.MountRowForTest(infra979), api.MountRowForTest(plain))
	for index := range routes {
		(*core.ApiRouteRefForTest(&routes[index])) = *core.NewRouteRefForTest(core.RouteRefFieldsForTest{Module: core.ModuleAPIForTest, Row: true})
	}
	hook := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: "/api/v2/_test/probe-plain"}, Version: core.ApiV2ForTest,
		Ref: *core.NewRouteRefForTest(core.RouteRefFieldsForTest{Module: core.ModuleAPIForTest})})
	routes = append(routes, hook)
	faults := api.ApplyRefusalFormsForTest(routes, core.PackageRegistriesForTest())
	if len(faults) != 2 || !strings.Contains(faults[0], "/probe-infra979") || !strings.Contains(faults[1], "/probe-infra979") {
		t.Errorf("the table's faults are %q, want the OfINFRA979 row's two mounts alone", faults)
	}
	for _, route := range routes {
		want := core.RefusalProblem
		if strings.HasSuffix(route.Pattern, "/probe-plain") {
			want = core.RefusalPlain
		}
		if route.RefusalForm != want {
			t.Errorf("%s %s states the form %d, want %d", route.Method, route.Pattern, route.RefusalForm, want)
		}
	}
	for _, route := range routes {
		if (core.ApiRouteRefusalFormForTest(route) == apirefusal.V2Problem) != (route.Version == core.ApiV2ForTest && route.RefusalForm == core.RefusalProblem) {
			t.Errorf("%s %s answers in the form %s", route.Method, route.Pattern, core.ApiRouteRefusalFormForTest(route))
		}
	}
}
