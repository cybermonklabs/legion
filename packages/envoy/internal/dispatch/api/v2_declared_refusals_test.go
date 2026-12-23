package api

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

// Every /api/v2 row is held to its policy (apiRoute.refusalPolicy) by the requests that reach it,
// on a route tour of its own: each step's own request, the refusals the tour draws of each step (a
// query key the route does not declare, each path value naming no stored object, no credential,
// and tourRefusals), the steps of the rows OfINFRA979 marks, which the tour does not walk
// (infra979Steps), and the refusals of a handler the tour draws none of (heldRefusals). Each
// request carries a receiver of the violations its writes make (sendHeld), so a handler that
// writes a code its row does not declare, or a layer of a row the rules of /api/v2 bind that
// writes one the document does not name for it, fails the request's subtest, naming the route,
// the scope of the write and the code. A row no request reaches fails too.
func TestEveryV2RowsHandlerIsHeldToItsRefusals(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	rows := map[string]apiRoute{}
	for _, route := range tour.served.routes() {
		if route.refusalPolicy() != nil {
			rows[route.Method+" "+route.Pattern] = route
		}
	}
	rowOf := func(t *testing.T, step tourStep) apiRoute {
		t.Helper()
		route, held := rows[step.route()]
		if !held {
			t.Fatalf("%s is no /api/v2 row a refusal policy holds", step.route())
		}
		return route
	}
	// refuse sends a request drawn to be refused with want: one answered another way reaches no
	// path that writes want, and holds that path to nothing.
	refuse := func(t *testing.T, route apiRoute, request tourRequest, want apicode.Code) {
		t.Helper()
		response := sendHeld(t, tour, route, request)
		if code, _ := refusalOf(t, response); code != want.Name() || response.Code != want.Status() {
			t.Errorf("answered %d %s, want %d %s", response.Code, response.Body.String(), want.Status(), want.Name())
		}
	}

	first := map[string]tourStep{}
	for _, step := range slices.Concat(tourSteps(), infra979Steps()) {
		_, seen := first[step.route()]
		if !seen {
			first[step.route()] = step
		}
		t.Run(step.name(), func(t *testing.T) {
			route := rowOf(t, step)
			// A refusal below changes nothing it names, so each sends what one setup made.
			setup := step.Setup(t, tour)
			t.Run("its own request", func(t *testing.T) {
				if response := sendHeld(t, tour, route, setup); response.Code != step.Status {
					t.Errorf("answered %d %s, want %d", response.Code, response.Body.String(), step.Status)
				}
			})
			// A row OfINFRA979 marks reads its own query, and ignores a key it does not
			// declare.
			if route.v2Bound() {
				t.Run("an undeclared query key", func(t *testing.T) {
					request := setup
					request.Query = withQueryValue(request.Query, "zz_undeclared", "1")
					sendHeld(t, tour, route, request)
				})
			}
			for _, missing := range step.Missing {
				t.Run("{"+missing.Param+"} naming no stored object", func(t *testing.T) {
					request := setup
					request.Path = maps.Clone(request.Path)
					request.Path[missing.Param] = missing.Value
					sendHeld(t, tour, route, request)
				})
			}
			if route.Auth != authPublic {
				t.Run("no credential", func(t *testing.T) {
					request := setup
					request.As = tourCaller{}
					sendHeld(t, tour, route, request)
				})
			}
			if seen {
				return
			}
			for _, refusal := range heldRefusals[step.route()] {
				t.Run(refusal.Name, func(t *testing.T) {
					refuse(t, route, refusal.Change(t, tour, setup), refusal.Code)
				})
			}
		})
	}
	for _, name := range slices.Sorted(maps.Keys(heldRefusals)) {
		if _, stepped := first[name]; !stepped {
			t.Errorf("heldRefusals names %s, which no step calls", name)
		}
	}

	// The tour's own refusals each send a setup of their own, as the tour sends them.
	for _, name := range slices.Sorted(maps.Keys(tourRefusals)) {
		step, stepped := first[name]
		if !stepped {
			t.Errorf("tourRefusals names %s, which no step calls", name)
			continue
		}
		for _, refusal := range tourRefusals[name] {
			t.Run(name+": "+refusal.Name, func(t *testing.T) {
				refuse(t, rowOf(t, step), refusal.Change(t, tour, step.Setup(t, tour)), refusal.Code)
			})
		}
	}

	var unreached []string
	for _, name := range slices.Sorted(maps.Keys(rows)) {
		if _, stepped := first[name]; !stepped {
			unreached = append(unreached, name)
		}
	}
	if len(unreached) > 0 {
		t.Errorf("no request of this test reaches %d /api/v2 rows a refusal policy holds:\n\t%s\n"+
			"Give a row the rules of /api/v2 bind its step of the route tour, and a row OfINFRA979 marks its step in infra979Steps.",
			len(unreached), strings.Join(unreached, "\n\t"))
	}
}

// sendHeld sends request to route through the tour's server with a receiver of the violations its
// writes make (apirefusal.WithViolationReport), and fails t for each, naming the route, the scope
// the write was made in and the code. The receiver hears this request alone, where the route's
// Report, which TestMain fails the binary on, hears every test's requests of the route.
func sendHeld(t *testing.T, tour *routeTour, route apiRoute, request tourRequest) *httptest.ResponseRecorder {
	t.Helper()
	// A write made on a goroutine the handler started can come while the violations are read.
	var heard struct {
		sync.Mutex
		violations []apirefusal.Violation
	}
	sending := tour.request(t, route, request, "")
	sending = sending.WithContext(apirefusal.WithViolationReport(sending.Context(), func(violation apirefusal.Violation) {
		heard.Lock()
		defer heard.Unlock()
		heard.violations = append(heard.violations, violation)
	}))
	response := tour.serve(sending)
	heard.Lock()
	defer heard.Unlock()
	for _, violation := range heard.violations {
		t.Errorf("%s: the %s wrote %s: %s", violation.Route, violation.Scope, violation.Code, violation.Detail)
	}
	return response
}

// tourLegionDaemon is the Legion daemon infra979Steps name for a project: no daemon answers it, so
// the project's board shows empty columns and the read's failure.
const tourLegionDaemon = "https://legion-tour.internal"

// infra979Steps are this test's steps of the rows OfINFRA979 marks, which the route tour does
// not walk: each a request its row answers as the step names, as alice signed in at a browser.
// heldRefusals holds each refusal their handlers write.
func infra979Steps() []tourStep {
	alice := tourPerson("alice")
	configured := func(t *testing.T, tour *routeTour) tourRequest {
		tour.deployRun(t)
		return tourRequest{As: alice}
	}
	onProject := func(daemon bool, query url.Values, body any) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			project := tour.project(t)
			if daemon {
				nameLegionDaemon(t, tour.handler, project, tourLegionDaemon)
			}
			return tourRequest{Path: map[string]string{"key": project}, Query: query, Body: body, As: alice}
		}
	}
	return []tourStep{
		{Method: http.MethodGet, Pattern: "/delivery/measures", Status: http.StatusOK, Setup: configured},
		{Method: http.MethodGet, Pattern: "/delivery/pipeline", Status: http.StatusOK, Setup: configured},
		{Method: http.MethodGet, Pattern: "/delivery/timeline", Status: http.StatusOK, Setup: configured},
		{Method: http.MethodGet, Pattern: "/projects/{key}/legion/board", Status: http.StatusOK, Setup: onProject(true, nil, nil)},
		{Method: http.MethodDelete, Pattern: "/projects/{key}/legion/daemon", Status: http.StatusNoContent, Setup: onProject(true, nil, nil)},
		{Method: http.MethodGet, Pattern: "/projects/{key}/legion/daemon", Status: http.StatusOK, Setup: onProject(true, nil, nil)},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/legion/daemon", Status: http.StatusOK,
			Setup: onProject(false, nil, map[string]any{"state_url": tourLegionDaemon}),
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/legion/observations", Status: http.StatusOK,
			Setup: onProject(false, url.Values{"from": {"2026-01-01T00:00:00Z"}, "to": {"2027-01-01T00:00:00Z"}}, nil),
		},
		{Method: http.MethodGet, Pattern: "/settings/delivery", Status: http.StatusOK, Setup: configured},
		{
			// A repository the tour's GitHub shows the App, which the write proves it reads.
			Method: http.MethodPut, Pattern: "/settings/delivery", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Body: map[string]any{
					"deploy_repo": tour.architectureRepo(t), "deploy_workflow_path": ".github/workflows/deploy.yml",
					"production_job_names": []string{"release"}, "pr_checks_workflow_path": ".github/workflows/pr-checks.yml",
					"population_authors": []string{"octocat"},
				}, As: alice}
			},
		},
	}
}

// heldRefusals are refusals of a handler the route tour draws none of, by the route their step
// calls, "<method> /api/v2<pattern>", each the request of the route's first step changed as a
// tourRefusal changes it: a person's read of an exclusion roster, which only the project's
// read-only service reads, and each refusal the handlers of the rows OfINFRA979 marks write
// (infra979Steps).
var heldRefusals = map[string][]tourRefusal{
	"GET /api/v2/projects/{key}/exclusion-roster": {
		{Name: "a person's read", Change: refusalAsBob, Code: apicode.ServiceCallerRequired},
	},
	"GET /api/v2/delivery/measures": deliveryReadRefusals("from"),
	"GET /api/v2/delivery/pipeline": deliveryReadRefusals("at"),
	"GET /api/v2/delivery/timeline": deliveryReadRefusals("from"),
	"GET /api/v2/projects/{key}/legion/board": append(legionProjectRefusals(),
		tourRefusal{Name: "a project that names no daemon", Change: refusalBareProject, Code: apicode.LegionNotConfigured}),
	"DELETE /api/v2/projects/{key}/legion/daemon": append(legionProjectRefusals(),
		tourRefusal{Name: "a project that names no daemon", Change: refusalBareProject, Code: apicode.NotFound},
		tourRefusal{Name: "a settings token, which proves no session and names none", Change: refusalAsSettingsToken, Code: apicode.ActorKind}),
	"GET /api/v2/projects/{key}/legion/daemon": legionProjectRefusals(),
	"PUT /api/v2/projects/{key}/legion/daemon": slices.Concat(legionProjectRefusals(), jsonBodyRefusals("state_url"), []tourRefusal{
		{Name: "a state_url that is no URL", Change: refusalBody("state_url", "not-a-url"), Code: apicode.LegionSettingInput},
	}),
	"GET /api/v2/projects/{key}/legion/observations": append(legionProjectRefusals(),
		tourRefusal{Name: "no window", Change: refusalWithoutWindow, Code: apicode.InvalidQuery},
		tourRefusal{Name: "a limit of 0", Change: refusalQueryReplaced("limit", "0"), Code: apicode.InvalidLimit},
		tourRefusal{Name: "an offset below 0", Change: refusalQueryReplaced("offset", "-1"), Code: apicode.InvalidOffset}),
	"PUT /api/v2/settings/delivery": append(jsonBodyRefusals("deploy_workflow_path"),
		tourRefusal{Name: "a deploy_repo that is no owner/name", Change: refusalBody("deploy_repo", "no-slash"), Code: apicode.SourceInput},
		tourRefusal{Name: "no population author", Change: refusalBody("population_authors", []string{}), Code: apicode.DeliverySettingsInput},
		tourRefusal{Name: "a repository the App cannot read", Change: refusalBody("deploy_repo", "tour/unreadable"), Code: apicode.DeliverySettingsAccess}),
}

// deliveryReadRefusals are the refusals of a delivery read whose time key timeKey names no time,
// and of one made with no delivery settings.
func deliveryReadRefusals(timeKey string) []tourRefusal {
	return []tourRefusal{
		{Name: "a " + timeKey + " that is no time", Change: refusalQuery(timeKey, "not-a-time"), Code: apicode.InvalidQuery},
		{Name: "no delivery settings", Change: withoutDeliverySettings, Code: apicode.DeliveryNotConfigured},
	}
}

// legionProjectRefusals are the refusals of the {key} of a Legion route (legionProject).
func legionProjectRefusals() []tourRefusal {
	return []tourRefusal{
		{Name: "a key that is no project key", Change: refusalPath("key", "lower"), Code: apicode.InvalidProject},
		{Name: "a project that does not exist", Change: refusalPath("key", "NOPE"), Code: apicode.ProjectNotFound},
	}
}

// jsonBodyRefusals are the refusals of a handler that reads its own JSON body (decodeJSON), drawn
// by its step's body sent as a multipart upload, and by member set to a number, to a string past
// the body's bound and to a string holding U+0000.
func jsonBodyRefusals(member string) []tourRefusal {
	return []tourRefusal{
		{Name: "a body that is no JSON", Change: refusalAsUpload, Code: apicode.JSONContentType},
		{Name: member + " that is a number", Change: refusalBody(member, 5), Code: apicode.InvalidJSON},
		{Name: "a body past its bound", Code: apicode.RequestTooLarge, Change: func(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
			return refusalBody(member, strings.Repeat("a", int(maxJSONRequestBytes)))(t, tour, request)
		}},
		{Name: member + " holding U+0000", Change: refusalBody(member, "a\x00b"), Code: apicode.NULCharacter},
	}
}

// refusalBareProject is a tourRefusal's change that names in its step's path a project of its own,
// which names no Legion daemon.
func refusalBareProject(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	request.Path = map[string]string{"key": tour.project(t)}
	return request
}

// refusalAsSettingsToken is a tourRefusal's change that sends its step's request, with the body
// it has, on a personal token of alice's holding the settings scope alone: a bearer that the
// settings scope's gate admits and that proves no session.
func refusalAsSettingsToken(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	request.As = tourBearer(personalTokenOwnedBy(t, tour.database, "alice", model.ScopeSettings))
	return request
}

// refusalAsUpload is a tourRefusal's change that sends its step's body as a multipart upload of
// one JSON file, which is no JSON body.
func refusalAsUpload(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
	request.Body = tourUpload{Filename: "body.json", ContentType: "application/json", Content: []byte("{}")}
	return request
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

// writesCode is a handler that writes code through the error writer, as a handler does.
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
		// The handler returns what a store helper returns and leaves it to writeHandlerError, which
		// answers 503 DATABASE_UNAVAILABLE, a code no row declares and the policy holds every handler
		// to, so it is no violation. Called directly, with no handler scope, it answers the same.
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

	t.Run("each violation is listed with what finds its write", func(t *testing.T) {
		t.Parallel()
		// TestMain prints the listing when it fails the binary: each violation on one line of its
		// own, which names its route, the scope of the write, its code and why.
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
