package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

var routePolicyViolations struct {
	mu       sync.Mutex
	recorded []apirefusal.Violation
}

func recordRoutePolicyViolation(violation apirefusal.Violation) {
	routePolicyViolations.mu.Lock()
	defer routePolicyViolations.mu.Unlock()
	routePolicyViolations.recorded = append(routePolicyViolations.recorded, violation)
}

func routePolicyViolationsOf(route string) []apirefusal.Violation {
	routePolicyViolations.mu.Lock()
	defer routePolicyViolations.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(routePolicyViolations.recorded), func(v apirefusal.Violation) bool { return v.Route != route })
}

func takeRoutePolicyViolations(route string) []apirefusal.Violation {
	routePolicyViolations.mu.Lock()
	defer routePolicyViolations.mu.Unlock()
	taken := slices.DeleteFunc(slices.Clone(routePolicyViolations.recorded), func(v apirefusal.Violation) bool { return v.Route != route })
	routePolicyViolations.recorded = slices.DeleteFunc(routePolicyViolations.recorded, func(v apirefusal.Violation) bool { return v.Route == route })
	return taken
}

func leftRoutePolicyViolations() []apirefusal.Violation {
	routePolicyViolations.mu.Lock()
	defer routePolicyViolations.mu.Unlock()
	return slices.Clone(routePolicyViolations.recorded)
}

func formatRoutePolicyViolations(violations []apirefusal.Violation) string {
	var out strings.Builder
	fmt.Fprintf(&out, "api: %d refusal(s) written with a code their route does not declare:\n", len(violations))
	for _, violation := range violations {
		fmt.Fprintf(&out, "  %s: the %s wrote %s: %s\n", violation.Route, violation.Scope, violation.Code, violation.Detail)
	}
	out.WriteString("A handler's refusal is declared by its row (Refusals) or is a code the row's columns derive (handlerRefusalCodes);\n")
	out.WriteString("a layer's is one the published document names for the row (apiRoute.refusalPolicy).\n")
	return out.String()
}

func probeRoute(t *testing.T, row routeRow, name string, handler http.HandlerFunc) (string, http.Handler) {
	t.Helper()
	mux := http.NewServeMux()
	served := register(mux, t.Context(), Deps{AgentTokens: sharedAgentTokens(t, "agent-token")})
	testcleanup.Add(t, func() { waitBackgroundOf(t, served) })
	row.Versions, row.Pattern, row.Handler = onlyV2, "/probe-"+name, handler
	routes := mountRow(row)
	if len(routes) != 1 {
		t.Fatalf("a row served at /api/v2 alone is mounted %d times", len(routes))
	}
	mux.HandleFunc(routes[0].Method+" "+routes[0].Pattern, served.routeHandler(routes[0]))
	return routes[0].Method + " " + routes[0].Pattern, mux
}

func writesCode(code apicode.Code) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { writeError(w, r, code, "the probe's refusal") }
}

// A handler that writes a code its row does not declare is a violation, reported with the route,
// the scope it wrote in and the code, on a row the rules of /api/v2 bind and on a row OfINFRA979
// marks alike; and so is one that writes a code only a layer writes, or one the document
// publishes that its row's columns do not derive. A layer's write outside what the document names
// for its row is a violation too, and a declared code, the server's own fault and the missing
// store's DATABASE_UNAVAILABLE, from a handler or a layer, are none. The writer answers a
// violation as it would have answered it.
func TestAV2HandlerWritingAnUndeclaredCodeFails(t *testing.T) {
	t.Parallel()

	declaring := func() routeRow {
		row := madeUpRow()
		row.Refusals = []apicode.Refusal{{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound}}
		return row
	}
	infra979Row := func() routeRow {
		row := declaring()
		row.OfINFRA979 = true
		return row
	}
	violation := func(name string, scope apirefusal.Scope, code apicode.Code) apirefusal.Violation {
		return apirefusal.Violation{Route: "GET /api/v2/probe-" + name, Scope: scope, Code: code, Detail: "the code is not declared by its route"}
	}

	t.Run("a handler's write", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name    string
			row     routeRow
			wrote   apicode.Code
			status  int
			violate bool
		}{
			{"a code the row lacks", declaring(), apicode.NotFound, http.StatusNotFound, true},
			{"a code an INFRA-979 row lacks", infra979Row(), apicode.NotFound, http.StatusNotFound, true},
			{"a code only a layer writes", declaring(), apicode.InvalidQuery, http.StatusBadRequest, true},
			{"a code the document publishes and the columns do not derive", declaring(), apicode.ResultsOnlyToken, http.StatusForbidden, true},
			{"an actor code on a row that names no writer", declaring(), apicode.ActorSessionMismatch, http.StatusForbidden, true},
			{"the missing store", declaring(), apicode.DatabaseUnavailable, http.StatusServiceUnavailable, false},
			{"the missing store on an INFRA-979 row", infra979Row(), apicode.DatabaseUnavailable, http.StatusServiceUnavailable, false},
			{"a declared code", declaring(), apicode.IssueNotFound, http.StatusNotFound, false},
			{"a declared code of an INFRA-979 row", infra979Row(), apicode.IssueNotFound, http.StatusNotFound, false},
			{"the server's own fault", declaring(), apicode.InternalError, http.StatusInternalServerError, false},
			{"a caller's refusal", declaring(), apicode.Unauthorized, http.StatusUnauthorized, false},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				name := strings.NewReplacer(" ", "-", "'", "", ",", "").Replace(row.name)
				route, mux := probeRoute(t, row.row, name, writesCode(row.wrote))
				response := tokenRequest(t, mux, http.MethodGet, "/api/v2/probe-"+name, nil, "agent-token", "")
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

	t.Run("a handler's store helper error", func(t *testing.T) {
		t.Parallel()
		route, mux := probeRoute(t, declaring(), "a-missing-store", func(w http.ResponseWriter, r *http.Request) {
			(&server{}).writeHandlerError(w, r, fmt.Errorf("read: %w", errDatabaseUnavailable))
		})
		response := tokenRequest(t, mux, http.MethodGet, "/api/v2/probe-a-missing-store", nil, "agent-token", "")
		if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "DATABASE_UNAVAILABLE" {
			t.Errorf("a handler that met the missing store answered %d %s, want 503 DATABASE_UNAVAILABLE", response.Code, response.Body.String())
		}
		if got := takeRoutePolicyViolations(route); len(got) != 0 {
			t.Errorf("the handler's answer of the missing store recorded %+v, want none", got)
		}
		direct := httptest.NewRecorder()
		(&server{}).writeHandlerError(direct, httptest.NewRequest(http.MethodGet, "/", nil), errDatabaseUnavailable)
		if code, _ := refusalOf(t, direct); direct.Code != http.StatusServiceUnavailable || code != "DATABASE_UNAVAILABLE" {
			t.Errorf("writeHandlerError of the missing store with no handler scope answered %d %s, want 503 DATABASE_UNAVAILABLE", direct.Code, direct.Body.String())
		}
	})

	t.Run("a layer's write", func(t *testing.T) {
		t.Parallel()
		for _, layer := range []struct {
			name    string
			row     routeRow
			wrote   apicode.Code
			violate bool
		}{
			{"a code outside what the document names", declaring(), apicode.FileStoreUnavailable, true},
			{"a code the document names", declaring(), apicode.QueryKeyUnknown, false},
			{"a code the row declares", declaring(), apicode.IssueNotFound, false},
			{"a code the document leaves out on purpose", declaring(), apicode.OriginRefused, false},
			{"the missing store", declaring(), apicode.DatabaseUnavailable, false},
			{"any code on an INFRA-979 row", infra979Row(), apicode.FileStoreUnavailable, false},
		} {
			t.Run(layer.name, func(t *testing.T) {
				t.Parallel()
				name := "layer-" + strings.NewReplacer(" ", "-").Replace(layer.name)
				row := layer.row
				row.Versions, row.Pattern = onlyV2, "/probe-"+name
				route := mountRow(row)[0]
				mux := http.NewServeMux()
				mux.HandleFunc(route.Method+" "+route.Pattern, withMountedRoute(route, loneCRWarner{}, writesCode(layer.wrote)))
				response := httptest.NewRecorder()
				mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/probe-"+name, nil))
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
		row := declaring()
		row.Pattern = "/probe-another-mount"
		for _, route := range mountRow(row) {
			if route.Version == apiV1 && route.refusalPolicy() != nil {
				t.Errorf("%s carries a refusal policy", route.Pattern)
			}
		}
		hook := apiRoute{Version: apiV2, routeRow: row}
		if hook.refusalPolicy() != nil {
			t.Error("a route with no row carries a refusal policy")
		}
	})

	t.Run("each violation is listed with what finds its write", func(t *testing.T) {
		t.Parallel()
		violations := []apirefusal.Violation{
			{Route: "GET /api/v2/widgets", Scope: apirefusal.ScopeHandler, Code: apicode.NotFound, Detail: "the first reason"},
			{Route: "PUT /api/v2/widgets/{id}", Scope: apirefusal.ScopeLayer, Code: apicode.FileStoreUnavailable, Detail: "the second reason"},
		}
		got := formatRoutePolicyViolations(violations)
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
