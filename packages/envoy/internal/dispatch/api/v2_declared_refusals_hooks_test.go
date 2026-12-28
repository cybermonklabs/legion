//go:build testhooks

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
)

const heldGroups = 4

// Every /api/v2 row is held to its policy (apiRoute.refusalPolicy) by the requests that reach it:
// each step's own request, the refusals the tour draws of each step (a query key the route does not
// declare, each path value naming no stored object, no credential, and tourRefusals), the steps of
// the rows OfINFRA979 marks, which the tour does not walk (infra979Steps), and the refusals of a
// handler the tour draws none of (heldRefusals). Each request carries a receiver of the violations
// its writes make (sendHeld), so a handler that writes a code its row does not declare, or a layer
// of a row the rules of /api/v2 bind that writes one the document does not name for it, fails the
// request's subtest, naming the route, the scope of the write and the code. A row no request
// reaches fails too. The requests run in heldGroups subtests beside each other, each on a route
// tour of its own, which keeps the case within the 60-second cap of a Bazel test case.
func TestEveryV2RowsHandlerIsHeldToItsRefusals(t *testing.T) {
	t.Parallel()
	rows := map[string]apiRoute{}
	for _, route := range readOnlyTable() {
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

	steps := slices.Concat(tourSteps(), infra979Steps())
	first := map[string]tourStep{}
	for _, step := range steps {
		if _, seen := first[step.route()]; !seen {
			first[step.route()] = step
		}
	}
	for _, name := range slices.Sorted(maps.Keys(heldRefusals)) {
		if _, stepped := first[name]; !stepped {
			t.Errorf("heldRefusals names %s, which no step calls", name)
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

	for group := range heldGroups {
		t.Run(fmt.Sprintf("group %d of %d", group+1, heldGroups), func(t *testing.T) {
			t.Parallel()
			tour := newRouteTour(t)
			for index := group; index < len(steps); index += heldGroups {
				step := steps[index]
				t.Run(step.name(), func(t *testing.T) { holdStep(t, tour, rowOf(t, step), step) })
			}
			tour.walkRefusals(t, "tourRefusals", refusalGroup(tourRefusals, group, heldGroups), first, rowOf, refuseHeld)
		})
	}
}

func holdStep(t *testing.T, tour *routeTour, route apiRoute, step tourStep) {
	tour, setup := step.setup(t, tour)
	t.Run("its own request", func(t *testing.T) {
		if response := sendHeld(t, tour, route, setup); response.Code != step.Status {
			t.Errorf("answered %d %s, want %d", response.Code, response.Body.String(), step.Status)
		}
	})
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
	if !route.Caller.Kind.facts().noCredential {
		t.Run("no credential", func(t *testing.T) {
			request := setup
			request.As = tourCaller{}
			sendHeld(t, tour, route, request)
		})
	}
	for _, refusal := range heldRefusals[step.route()] {
		t.Run(refusal.Name, func(t *testing.T) {
			refuseHeld(t, tour, route, refusal.Change(t, tour, setup), refusal)
		})
	}
}

func refuseHeld(t *testing.T, tour *routeTour, route apiRoute, request tourRequest, refusal tourRefusal) {
	t.Helper()
	want := refusal.Code
	response := sendHeld(t, tour, route, request)
	if code, _ := refusalOf(t, response); code != want.Name() || response.Code != want.Status() {
		t.Errorf("answered %d %s, want %d %s", response.Code, response.Body.String(), want.Status(), want.Name())
	}
}

func sendHeld(t *testing.T, tour *routeTour, route apiRoute, request tourRequest) *httptest.ResponseRecorder {
	t.Helper()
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

const tourLegionDaemon = "https://legion-tour.internal"

func infra979Steps() []tourStep {
	alice := tourPerson("alice")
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
		{
			Method: http.MethodGet, Pattern: "/settings/delivery", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest { return tourRequest{As: alice} },
		},
		{
			Method: http.MethodPut, Pattern: "/settings/delivery", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				repo := tour.architectureRepo(t)
				for _, workflow := range []string{".github/workflows/deploy.yml", ".github/workflows/pr-checks.yml"} {
					tour.github.answer(http.MethodGet, "/repos/"+repo+"/actions/workflows/"+workflow, func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						_, _ = fmt.Fprintf(w, `{"path":%q}`, workflow)
					})
				}
				return tourRequest{Body: map[string]any{
					"deploy_repo": repo, "deploy_workflow_path": ".github/workflows/deploy.yml",
					"production_job_names": []string{"release"}, "pr_checks_workflow_path": ".github/workflows/pr-checks.yml",
					"population_authors": []string{"octocat"},
				}, As: alice}
			},
		},
	}
}

var heldRefusals = map[string][]tourRefusal{
	"GET /api/v2/projects/{key}/exclusion-roster": {
		{Name: "a person's read", Change: refusalAsBob, Code: apicode.ServiceCallerRequired},
	},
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

func legionProjectRefusals() []tourRefusal {
	return []tourRefusal{
		{Name: "a key that is no project key", Change: refusalPath("key", "lower"), Code: apicode.InvalidProject},
		{Name: "a project that does not exist", Change: refusalPath("key", "NOPE"), Code: apicode.ProjectNotFound},
	}
}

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

func refusalBareProject(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	request.Path = map[string]string{"key": tour.project(t)}
	return request
}

func refusalAsSettingsToken(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	request.As = tourBearer(personalTokenOwnedBy(t, tour.database, "alice", model.ScopeSettings))
	return request
}

func refusalAsUpload(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
	request.Body = tourUpload{Filename: "body.json", ContentType: "application/json", Content: []byte("{}")}
	return request
}
