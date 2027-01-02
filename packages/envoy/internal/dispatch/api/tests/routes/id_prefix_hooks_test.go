//go:build testhooks

package routes_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
)

// A route's ID names the 404 that route answers for an id of its kind it does not hold - a route
// file's declaration states it, and a routeRow its IDs column - and the prefix layer answers a
// prefix that names none with that code, copied there by hand (resolvePathValue). This drives
// every resolving route of both versions with a whole uuid nothing carries - which the layer
// leaves as written (mentions.IsIDPrefix), so the answer is the handler's own - and holds what the
// handler writes to what the table claims, the {block_id} of the block routes with a document
// that exists and a block id nothing carries. A /api/v1 route is sent a probe of its own; a /api/v2
// route is sent the request of the route tour's step of it that sends that wildcard missing
// (tourStep.Missing), its first step where none does, which its decoder reads. A route with cases is
// sent one request for each case whose entry resolves an id. A route whose code is wrong fails by
// its own name.
func everyResolvingIDRouteAnswersTheNotFoundItNames(t *testing.T, inventory routeInventory) {
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: true, Register: inventory.register})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Unknown ids", "# Spec\n\nA passage.")
	unknown := apitest.ChosenID("e0000009", 7)
	fill := func(pattern, id, blockID string) string {
		path := strings.ReplaceAll(pattern, "/issues/{key}", "/issues/"+issue.Key)
		path = strings.ReplaceAll(path, "{id}", id)
		path = strings.ReplaceAll(path, "{block_id}", blockID)
		path = strings.ReplaceAll(path, "{session_id}", "s1")
		path = strings.ReplaceAll(path, "{number}", "1")
		return strings.ReplaceAll(path, "{attempt}", "1")
	}
	resolvesAnID := func(route core.ApiRouteForTest) bool { return route.IDs != nil && core.ResolvesForTest(*route.IDs) }
	v1Resolves := func(route core.ApiRouteForTest) bool {
		return route.Version == core.ApiV1ForTest && resolvesAnID(route)
	}
	v1Visits := inventory.visits(t, true, v1Resolves)
	for _, route := range inventory.routes {
		name := route.Method + " " + route.Pattern
		if !v1Resolves(route) {
			continue
		}
		if !inventory.sends(name) {
			v1Visits.Add(route)
			continue
		}
		entry := *route.IDs
		t.Run(name, func(t *testing.T) {
			probe := unknownIDRouteProbes[name]
			type idProbe struct {
				what, path string
				want       apicode.Code
			}
			probes := []idProbe{}
			if entry.Kind != "" {
				probes = append(probes, idProbe{"an id", fill(route.Pattern, unknown, "b1"), entry.NotFound})
			}
			if entry.Blocks {
				probes = append(probes, idProbe{"a block id", fill(route.Pattern, issue.PrimaryArtifactID, unknown), entry.BlockNotFound})
			}
			for _, each := range probes {
				answer := unknownIDRouteRequest(t, handler, route.Method, each.path, probe, testserver.RouteProbeBody(route))
				if answer.Code != http.StatusNotFound {
					t.Fatalf("%s answers %d for %s nothing carries, not the 404 its ID names (%s): %s",
						name, answer.Code, each.what, each.want.V1Name(), answer.Body.String())
				}
				if code := apitest.DecodeBody[apitest.RefusalAnswer](t, answer).Code; code != each.want.V1Name() {
					t.Fatalf("%s answers 404 %q for %s nothing carries; its ID names %q, which is what a prefix nothing carries gets",
						name, code, each.what, each.want.V1Name())
				}
			}
			v1Visits.Add(route)
		})
	}

	t.Run("/api/v2", func(t *testing.T) {
		tour := inventory.routeTour(t)
		steps := inventory.tour
		stepOf := func(name, param string) (testserver.TourStep, bool) {
			var first *testserver.TourStep
			for index, step := range steps {
				if step.Route() != name {
					continue
				}
				if slices.ContainsFunc(step.Missing, func(missing testserver.TourMissing) bool { return missing.Param == param }) {
					return step, true
				}
				if first == nil {
					first = &steps[index]
				}
			}
			if first == nil {
				return testserver.TourStep{}, false
			}
			return *first, true
		}
		visits := inventory.visitsOfEntries(t, true, func(route core.ApiRouteForTest) bool {
			return testserver.Toured(route) && resolvesAnID(route)
		})
		for _, name := range slices.Sorted(maps.Keys(tour.Routes)) {
			route := tour.Routes[name]
			if !resolvesAnID(route) {
				continue
			}
			if !inventory.sends(name) {
				visits.Add(route)
				continue
			}
			t.Run(name, func(t *testing.T) {
				type idProbe struct {
					param string
					want  apicode.Code
				}
				var probes []idProbe
				if route.IDs.Kind != "" {
					probes = append(probes, idProbe{"id", route.IDs.NotFound})
				}
				if route.IDs.Blocks {
					probes = append(probes, idProbe{"block_id", route.IDs.BlockNotFound})
				}
				for _, probe := range probes {
					step, stepped := stepOf(name, probe.param)
					if !stepped {
						t.Fatalf("no step of the route tour calls %s, so its {%s} is sent missing nowhere", name, probe.param)
					}
					tour, request := step.SetupMethod(t, tour)
					request.Path = maps.Clone(request.Path)
					request.Path[probe.param] = unknown
					answer := tour.Send(t, route, request, "")
					code, _ := testserver.RefusalOf(t, answer)
					if answer.Code != http.StatusNotFound || code != probe.want.Name() {
						t.Fatalf("%s answers %d %s for a {%s} nothing carries, not the 404 %s its IDs name: %s",
							name, answer.Code, code, probe.param, probe.want.Name(), answer.Body.String())
					}
				}
				visits.Add(route)
			})
		}
		for _, name := range slices.Sorted(maps.Keys(tour.Routes)) {
			for _, entry := range tour.Routes[name].Entries {
				if !resolvesAnID(entry.Route) {
					continue
				}
				if !inventory.sends(name) {
					visits.Add(entry.Route)
					continue
				}
				t.Run(name+" "+entry.Name, func(t *testing.T) {
					step, stepped := stepOf(name, "")
					if !stepped {
						t.Fatalf("no step of the route tour calls %s, so no caller of it is known", name)
					}
					tour, request := step.SetupMethod(t, tour)
					pattern := entry.Route.Pattern
					if core.PatternNames(pattern, "key") {
						pattern = strings.ReplaceAll(pattern, "{key}", tour.Issue(t).Key)
					}
					asked := testserver.AtPublicAddress(t, inventory.routes, entry.Route, fill(pattern, unknown, "b1"), testserver.RouteProbeBodyValue(entry.Route))
					answer := tour.Send(t, tour.Routes[name], askedOf(t, tour.Routes[name], request, asked), "")
					code, _ := testserver.RefusalOf(t, answer)
					if want := cmp.Or(entry.Route.IDs.NotFound, entry.Route.IDs.BlockNotFound); answer.Code != http.StatusNotFound || code != want.Name() {
						t.Fatalf("%s answers %d %s for an id nothing carries, not the 404 %s that the IDs of the case name: %s",
							asked.Target, answer.Code, code, want.Name(), answer.Body.String())
					}
					visits.Add(entry.Route)
				})
			}
		}
	})
}

func askedOf(t *testing.T, served core.ApiRouteForTest, request testserver.TourRequest, asked testserver.Asked) testserver.TourRequest {
	t.Helper()
	at, err := url.Parse(asked.Target)
	if err != nil {
		t.Fatalf("read the target %s: %v", asked.Target, err)
	}
	request.Path = callerfixture.CallerMount{Method: served.Method, Pattern: served.Pattern}.PathValues(asked.Target)
	request.Query, request.Body = at.Query(), asked.Body
	return request
}

// A step of the tour names a thing that is there. A request for a case takes the caller of the step
// and nothing that the step names, so an id that nothing has is the one that is sent.
func TestARequestForACaseNamesNothingOfTheStepThatGivesItsCaller(t *testing.T) {
	t.Parallel()
	table := requestkit.MountRowForTest(core.RouteRowForTest{
		Method: http.MethodPatch, Pattern: "/made-up-asks/{id}", Versions: core.OnlyV2ForAPI,
		Cases: core.Cases{"ask": {Path: map[string]string{"id": "id"},
			Entry: core.RouteRowForTest{Method: http.MethodPatch, Pattern: "/asks/{id}/made-up-edit", Versions: core.OnlyV2ForAPI}}},
	})
	step := testserver.TourRequest{As: testserver.TourPerson("alice"), Path: map[string]string{"id": "there"}, Query: url.Values{"old": {"1"}}, Body: map[string]any{"old": 1}}
	asked := testserver.AtPublicAddress(t, table, table[0].Entries[0].Route, "/api/v2/asks/of-nothing/made-up-edit?new=1", map[string]any{"new": 1})
	want := testserver.TourRequest{As: step.As, Path: map[string]string{"id": "of-nothing"}, Query: url.Values{"new": {"1"}}, Body: map[string]any{"new": 1}}
	if request := askedOf(t, table[0], step, asked); !reflect.DeepEqual(request, want) {
		t.Errorf("the request for the case is %+v, want %+v", request, want)
	}
}

type unknownIDRouteProbe struct {
	body   any
	bearer bool
}

var unknownIDRouteProbes = map[string]unknownIDRouteProbe{
	"PATCH /api/v1/asks/{id}":                                {body: map[string]any{"question": "Which way?"}},
	"PUT /api/v1/asks/{id}/asked-of":                         {body: map[string]any{"asked_of": "alice"}},
	"PUT /api/v1/asks/{id}/agreement":                        {body: map[string]any{"answer_event_id": 1, "agreed": true}},
	"POST /api/v1/asks/{id}/resolve":                         {body: map[string]any{"kind": "resolved", "reason": "Settled elsewhere."}},
	"PATCH /api/v1/comments/{id}":                            {body: map[string]any{"body": "A remark."}},
	"POST /api/v1/comments/{id}/deliveries":                  {body: map[string]any{"actor": apitest.SessionActor(), "delivery": "btw"}},
	"POST /api/v1/comments/{id}/reply":                       {body: map[string]any{"actor": apitest.SessionActor(), "attempt": 1, "body": "A reply."}, bearer: true},
	"PATCH /api/v1/messages/{id}":                            {body: map[string]any{"body": "A corrected message."}},
	"POST /api/v1/messages/{id}/deliveries":                  {body: map[string]any{"actor": apitest.SessionActor(), "delivery": "btw"}},
	"POST /api/v1/messages/{id}/deliveries/{attempt}/accept": {bearer: true},
	"POST /api/v1/messages/{id}/reply":                       {body: map[string]any{"actor": apitest.SessionActor(), "attempt": 1, "body": "A reply."}, bearer: true},
	"POST /api/v1/artifacts/{id}/rebuild":                    {body: map[string]any{}},
	"PATCH /api/v1/artifacts/{id}":                           {body: map[string]any{"name": "Launch notes"}},
	"POST /api/v1/artifacts/{id}/versions":                   {body: map[string]any{"summary": "A named version"}},
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":     {body: map[string]any{"text_sha256": strings.Repeat("0", 64)}},
	"PUT /api/v1/me/documents/{id}/read":                     {body: map[string]any{"version": 1}},
	"POST /api/v1/artifacts/{id}/_test/delete-mark":          {body: map[string]any{"action": "mark"}},
}

func unknownIDRouteRequest(t *testing.T, handler http.Handler, method, path string, probe unknownIDRouteProbe, fallback string) *httptest.ResponseRecorder {
	t.Helper()
	if !probe.bearer {
		if probe.body != nil {
			return apitest.DispatchRequest(t, handler, method, path, probe.body, "alice")
		}
		if fallback == "" {
			return apitest.DispatchRequest(t, handler, method, path, nil, "alice")
		}
		return apitest.DispatchRequest(t, handler, method, path, json.RawMessage(fallback), "alice")
	}
	encoded := []byte(fallback)
	if probe.body != nil {
		var err error
		if encoded, err = json.Marshal(probe.body); err != nil {
			t.Fatalf("encode the probe of %s %s: %v", method, path, err)
		}
	}
	request := httptest.NewRequest(method, path, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}
