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

// routePolicyViolations are the refusals this test binary's requests wrote that their route's
// policy does not allow, in the order they were written; TestMain fails the binary when any is left.
var routePolicyViolations struct {
	mu       sync.Mutex
	recorded []apirefusal.Violation
}

// recordRoutePolicyViolation is the Report of every policy in this test binary, which TestMain
// sets as routePolicyReport.
func recordRoutePolicyViolation(violation apirefusal.Violation) {
	routePolicyViolations.mu.Lock()
	defer routePolicyViolations.mu.Unlock()
	routePolicyViolations.recorded = append(routePolicyViolations.recorded, violation)
}

// routePolicyViolationsOf is the violations recorded for route so far, left recorded.
func routePolicyViolationsOf(route string) []apirefusal.Violation {
	routePolicyViolations.mu.Lock()
	defer routePolicyViolations.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(routePolicyViolations.recorded), func(v apirefusal.Violation) bool { return v.Route != route })
}

// takeRoutePolicyViolations removes the violations recorded for route and answers them. A test
// whose route is made up to be refused takes what it expects, so the binary, which TestMain fails
// on any violation left, does not fail on it; a test names a route no other test mounts.
func takeRoutePolicyViolations(route string) []apirefusal.Violation {
	routePolicyViolations.mu.Lock()
	defer routePolicyViolations.mu.Unlock()
	taken := slices.DeleteFunc(slices.Clone(routePolicyViolations.recorded), func(v apirefusal.Violation) bool { return v.Route != route })
	routePolicyViolations.recorded = slices.DeleteFunc(routePolicyViolations.recorded, func(v apirefusal.Violation) bool { return v.Route == route })
	return taken
}

// leftRoutePolicyViolations is every violation still recorded: what TestMain fails the binary on.
func leftRoutePolicyViolations() []apirefusal.Violation {
	routePolicyViolations.mu.Lock()
	defer routePolicyViolations.mu.Unlock()
	return slices.Clone(routePolicyViolations.recorded)
}

// formatRoutePolicyViolations is the text TestMain prints for the violations it fails the binary
// on: one line for each, naming the route, the scope the write was made in, the code and why, then
// the way to fix it.
func formatRoutePolicyViolations(violations []apirefusal.Violation) string {
	var out strings.Builder
	fmt.Fprintf(&out, "api: %d refusal(s) written with a code their route does not declare:\n", len(violations))
	for _, violation := range violations {
		fmt.Fprintf(&out, "  %s: the %s wrote %s: %s\n", violation.Route, violation.Scope, violation.Code, violation.Detail)
	}
	out.WriteString("A handler's refusal is declared by its row (Refusals) or is a code the row's columns derive (apiRoute.handlerRefusalCodes);\n")
	out.WriteString("a layer's is one the published document names for the row (apiRoute.layerRefusalCodes).\n")
	return out.String()
}

// Every /api/v2 row is held to what it declares: its handler to apiRoute.handlerRefusalCodes (its
// Refusals, INTERNAL and the codes its columns derive) on every row, the nine rows of the
// INFRA-979 tree (OfINFRA979) included, whose handlers decode their own request and so declare
// every refusal they write, and the layers of a row the rules of /api/v2 bind to
// apiRoute.layerRefusalCodes. No other mount is held to anything: not a row's /api/v1 mount and
// not a test hook.
func TestEveryV2RowsHandlerIsHeldToItsRefusals(t *testing.T) {
	t.Parallel()
	served := &server{deps: Deps{TestHooksEnabled: true}}

	// What each INFRA-979 row's handler writes of its own, read from the handler (delivery.go,
	// delivery_measures.go, delivery_pipeline.go, legion_board.go, legion_observations.go,
	// settings_legion.go and settings_delivery.go) and declared by the row: a row of that tree not
	// named here has not had its handler read, and fails.
	jsonBody := []apicode.Code{apicode.JSONContentType, apicode.InvalidJSON, apicode.RequestTooLarge, apicode.NULCharacter}
	infra979 := map[string][]apicode.Code{
		"GET /api/v2/delivery/measures": {apicode.InvalidQuery, apicode.DeliveryNotConfigured},
		"GET /api/v2/delivery/pipeline": {apicode.InvalidQuery, apicode.DeliveryNotConfigured},
		"GET /api/v2/delivery/timeline": {apicode.InvalidQuery, apicode.DeliveryNotConfigured},
		"GET /api/v2/projects/{key}/legion/board": {
			apicode.InvalidProject, apicode.ProjectNotFound, apicode.LegionNotConfigured,
		},
		"DELETE /api/v2/projects/{key}/legion/daemon": {
			apicode.InvalidProject, apicode.ProjectNotFound, apicode.NotFound, apicode.ActorKind,
		},
		"GET /api/v2/projects/{key}/legion/daemon": {apicode.InvalidProject, apicode.ProjectNotFound},
		"GET /api/v2/projects/{key}/legion/observations": {
			apicode.InvalidProject, apicode.ProjectNotFound, apicode.InvalidQuery, apicode.InvalidLimit, apicode.InvalidOffset,
		},
		"PUT /api/v2/projects/{key}/legion/daemon": append([]apicode.Code{
			apicode.InvalidProject, apicode.ProjectNotFound, apicode.LegionSettingInput,
		}, jsonBody...),
		// The handler writes INTERNAL and the caller's codes alone: a setting nobody wrote is a 200
		// null.
		"GET /api/v2/settings/delivery": nil,
		"PUT /api/v2/settings/delivery": append([]apicode.Code{
			apicode.SourceInput, apicode.DeliverySettingsInput, apicode.DeliverySettingsAccess,
		}, jsonBody...),
	}
	seen := map[string]bool{}

	mounts := 0
	for _, route := range served.routes() {
		name := route.Method + " " + route.Pattern
		policy := route.refusalPolicy()
		if route.Version != apiV2 || !route.columns {
			// A /api/v1 mount, which keeps the answers it has, and a test hook, which has no row.
			if policy != nil {
				t.Errorf("%s carries a refusal policy, and is no /api/v2 row", name)
			}
			continue
		}
		mounts++
		if policy == nil {
			t.Errorf("%s is a /api/v2 row and carries no refusal policy", name)
			continue
		}
		if policy.Route != name {
			t.Errorf("%s: its policy names the route %q", name, policy.Route)
		}

		// The handler's set is the row type's one list, and holds what the row declares.
		want := route.handlerRefusalCodes()
		if len(policy.HandlerCodes) != len(codeSet(want)) {
			t.Errorf("%s: its handler is held to %d codes, handlerRefusalCodes lists %d", name, len(policy.HandlerCodes), len(codeSet(want)))
		}
		for _, code := range want {
			if !policy.HandlerCodes[code] {
				t.Errorf("%s: its handler is not held to %s, which handlerRefusalCodes lists", name, code.Name())
			}
		}
		if !policy.HandlerCodes[apicode.InternalError] {
			t.Errorf("%s: its handler may not write INTERNAL, the server's own fault", name)
		}
		for _, refusal := range route.Refusals {
			if !policy.HandlerCodes[refusal.Code] {
				t.Errorf("%s declares %s and its handler is not held to it", name, refusal.Code.Name())
			}
		}
		// A store the server lacks is a layer's answer: no handler may write it, whatever a row
		// declares.
		if policy.HandlerCodes[apicode.DatabaseUnavailable] {
			t.Errorf("%s: its handler may write DATABASE_UNAVAILABLE, which only the layer outside the handler answers", name)
		}

		// A layer is held on the rows the rules of /api/v2 bind, and only on them.
		if policy.CheckLayer != route.v2Bound() || route.v2Bound() == route.OfINFRA979 {
			t.Errorf("%s: CheckLayer = %v, want %v (OfINFRA979 %v)", name, policy.CheckLayer, route.v2Bound(), route.OfINFRA979)
		}
		if route.v2Bound() {
			layers := codeSet(route.layerRefusalCodes())
			if len(policy.LayerCodes) != len(layers) {
				t.Errorf("%s: its layers are held to %d codes, layerRefusalCodes lists %d", name, len(policy.LayerCodes), len(layers))
			}
			for _, left := range []apicode.Code{
				apicode.OriginRefused, apicode.HostMismatch, apicode.ForwardedForInvalid, apicode.SlowWriteCutOff, apicode.DatabaseUnavailable,
			} {
				if !policy.LayerCodes[left] {
					t.Errorf("%s: its layers may not write %s, which the published document leaves out on purpose", name, left.Name())
				}
				if _, published := openAPIOperationCodes(route)[left.Name()]; published {
					t.Errorf("%s: the published document names %s, which it leaves out of every operation", name, left.Name())
				}
			}
			for _, code := range want {
				if !policy.LayerCodes[code] {
					t.Errorf("%s: its layers may not write %s, which its handler may and the document names", name, code.Name())
				}
				if _, published := openAPIOperationCodes(route)[code.Name()]; !published {
					t.Errorf("%s: the published document leaves out %s, which its handler may write", name, code.Name())
				}
			}
		} else if policy.LayerCodes != nil {
			t.Errorf("%s: its layers are held to a set, and no layer of an INFRA-979 row is checked", name)
		}

		if !route.OfINFRA979 {
			continue
		}
		seen[name] = true
		declared, named := infra979[name]
		if !named {
			t.Errorf("%s is a row of the INFRA-979 tree this test has not read the handler of: name what the handler writes in the table above and declare it in the row's Refusals", name)
			continue
		}
		var got []apicode.Code
		for _, refusal := range route.Refusals {
			got = append(got, refusal.Code)
		}
		slices.SortFunc(got, func(a, b apicode.Code) int { return strings.Compare(a.Name(), b.Name()) })
		slices.SortFunc(declared, func(a, b apicode.Code) int { return strings.Compare(a.Name(), b.Name()) })
		if !slices.Equal(got, declared) {
			t.Errorf("%s declares %v, its handler writes %v", name, codeNames(got), codeNames(declared))
		}
	}
	if mounts == 0 {
		t.Fatal("the table holds no /api/v2 row")
	}
	for name := range infra979 {
		if !seen[name] {
			t.Errorf("%s is named as an INFRA-979 row and the table holds no such row", name)
		}
	}
}

// codeNames are the wire names of codes, for a test's message.
func codeNames(codes []apicode.Code) []string {
	names := make([]string, len(codes))
	for i, code := range codes {
		names[i] = code.Name()
	}
	return names
}

// probeRoute mounts row under a /api/v2 pattern no other test uses, at /api/v2 alone, behind the
// chain every row runs (routeHandler) on a server with no store and one shared token, with handler
// as its own, and answers the route's name and the mux that serves it.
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

// writesCode is a handler that writes code through the error writer, as a handler does, and not
// through writeHandlerError, which answers a missing store another way.
func writesCode(code apicode.Code) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { writeError(w, r, code, "the probe's refusal") }
}

// A handler that writes a code its row does not declare is a violation, reported with the route,
// the scope it wrote in and the code, on a row the rules of /api/v2 bind and on a row of the
// INFRA-979 tree alike; and so is one that writes a code only a layer writes, one the document
// publishes that its row's columns do not derive, or DATABASE_UNAVAILABLE written by the handler
// itself. A layer's write outside what the document names for its row is a violation too, and a
// declared code, the server's own fault and a missing store the layer answers are none. The writer
// answers a violation as it would have answered it.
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
			{"the missing store, written by the handler itself", declaring(), apicode.DatabaseUnavailable, http.StatusServiceUnavailable, true},
			{"the missing store, written by an INFRA-979 handler itself", infra979Row(), apicode.DatabaseUnavailable, http.StatusServiceUnavailable, true},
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
		// The handler returns what a store helper returns and leaves it to writeHandlerError: the
		// layer outside the handler answers 503 DATABASE_UNAVAILABLE, a write no row declares, and
		// none is a violation. Called directly, with no handler scope, it answers the same.
		route, mux := probeRoute(t, declaring(), "a-missing-store", func(w http.ResponseWriter, r *http.Request) {
			(&server{}).writeHandlerError(w, r, fmt.Errorf("read: %w", errDatabaseUnavailable))
		})
		response := tokenRequest(t, mux, http.MethodGet, "/api/v2/probe-a-missing-store", nil, "agent-token", "")
		if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "DATABASE_UNAVAILABLE" {
			t.Errorf("a handler that met the missing store answered %d %s, want 503 DATABASE_UNAVAILABLE", response.Code, response.Body.String())
		}
		if got := takeRoutePolicyViolations(route); len(got) != 0 {
			t.Errorf("the layer's answer of the missing store recorded %+v, want none", got)
		}
		direct := httptest.NewRecorder()
		(&server{}).writeHandlerError(direct, httptest.NewRequest(http.MethodGet, "/", nil), errDatabaseUnavailable)
		if code, _ := refusalOf(t, direct); direct.Code != http.StatusServiceUnavailable || code != "DATABASE_UNAVAILABLE" {
			t.Errorf("writeHandlerError of the missing store with no handler scope answered %d %s, want 503 DATABASE_UNAVAILABLE", direct.Code, direct.Body.String())
		}
	})

	t.Run("a layer's write", func(t *testing.T) {
		t.Parallel()
		// The layer's write is made by code outside the handler's call, which carries no handler
		// mark: the row's mount serves a bare writer, as the gates, the decoder and the drain do.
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
		// The row's /api/v1 mount keeps the answers it has, and a test hook has no row: neither
		// carries a policy, so the write of any code is no violation.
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

	t.Run("the violations are listed", func(t *testing.T) {
		t.Parallel()
		// What TestMain prints when it fails the binary: each violation's route, scope, code and
		// reason, which a reader can find the write of.
		got := formatRoutePolicyViolations([]apirefusal.Violation{
			{Route: "GET /api/v2/widgets", Scope: apirefusal.ScopeHandler, Code: apicode.NotFound, Detail: "the code is not declared by its route"},
			{Route: "PUT /api/v2/widgets/{id}", Scope: apirefusal.ScopeLayer, Code: apicode.FileStoreUnavailable, Detail: "the code is not declared by its route"},
		})
		for _, line := range []string{
			"2 refusal(s) written with a code their route does not declare",
			"GET /api/v2/widgets: the handler wrote " + apicode.NotFound.String(),
			"PUT /api/v2/widgets/{id}: the layer wrote " + apicode.FileStoreUnavailable.String(),
			"handlerRefusalCodes",
			"layerRefusalCodes",
		} {
			if !strings.Contains(got, line) {
				t.Errorf("the listing of violations lacks %q:\n%s", line, got)
			}
		}
	})
}
