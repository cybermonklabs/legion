//go:build testhooks

package routes_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

// A route's ID names the 404 that route answers for an id of its kind it does not hold - a route
// file's declaration states it, and a routeRow its IDs column - and the prefix layer answers a
// prefix that names none with that code, copied there by hand (resolvePathValue). This drives
// every resolving route of both versions with a whole uuid nothing carries - which the layer
// leaves as written (mentions.IsIDPrefix), so the answer is the handler's own - and holds what the
// handler writes to what the table claims, the {block_id} of the block routes with a document
// that exists and a block id nothing carries. A /api/v1 route is sent a probe of its own; a /api/v2
// route is sent the request of the route tour's step of it that sends that wildcard missing
// (tourStep.Missing), its first step where none does, which its decoder reads. A route whose code
// is wrong fails by its own name. The route that answers no 404 for an id it does not hold
// (NoNotFound) is held to that: its answer is anything but a 404.
func everyResolvingIDRouteAnswersTheNotFoundItNames(t *testing.T, table []core.ApiRouteForTest) {
	handler, database := testserver.NewTestHandlerWithTestHooks(t)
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
	for _, route := range table {
		name := route.Method + " " + route.Pattern
		if route.Version != core.ApiV1ForTest || route.IDs == nil || !core.ResolvesForTest(*route.IDs) {
			continue
		}
		entry := *route.IDs
		t.Run(name, func(t *testing.T) {
			probe := unknownIDRouteProbes[name]
			type idProbe struct {
				what, path string
				want       apicode.Code
				none       bool
			}
			probes := []idProbe{}
			if entry.Kind != "" {
				probes = append(probes, idProbe{"an id", fill(route.Pattern, unknown, "b1"), entry.NotFound, entry.NoNotFound})
			}
			if entry.Blocks {
				probes = append(probes, idProbe{"a block id", fill(route.Pattern, issue.PrimaryArtifactID, unknown), entry.BlockNotFound, false})
			}
			for _, each := range probes {
				if probe.at != nil {
					probe.body = probe.at(t, database.Pool)
				}
				answer := unknownIDRouteRequest(t, handler, route.Method, each.path, probe, testserver.RouteProbeBody(route))
				if each.none {
					if answer.Code == http.StatusNotFound {
						t.Fatalf("%s answers 404 %s for %s nothing carries; its ID says it answers none: %s",
							name, apitest.DecodeBody[apitest.RefusedAnswer](t, answer).Code, each.what, answer.Body.String())
					}
					continue
				}
				if answer.Code != http.StatusNotFound {
					t.Fatalf("%s answers %d for %s nothing carries, not the 404 its ID names (%s): %s",
						name, answer.Code, each.what, each.want.V1Name(), answer.Body.String())
				}
				if code := apitest.DecodeBody[apitest.RefusedAnswer](t, answer).Code; code != each.want.V1Name() {
					t.Fatalf("%s answers 404 %q for %s nothing carries; its ID names %q, which is what a prefix nothing carries gets",
						name, code, each.what, each.want.V1Name())
				}
			}
		})
	}

	t.Run("/api/v2", func(t *testing.T) {
		tour := testserver.NewRouteTourServing(t, apptest.RegisterModules).Walking(table)
		steps := testserver.TourSteps()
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
		driven := 0
		for _, name := range slices.Sorted(maps.Keys(tour.Routes)) {
			route := tour.Routes[name]
			if route.IDs == nil || !core.ResolvesForTest(*route.IDs) {
				continue
			}
			driven++
			t.Run(name, func(t *testing.T) {
				type idProbe struct {
					param string
					want  apicode.Code
					none  bool
				}
				var probes []idProbe
				if route.IDs.Kind != "" {
					probes = append(probes, idProbe{"id", route.IDs.NotFound, route.IDs.NoNotFound})
				}
				if route.IDs.Blocks {
					probes = append(probes, idProbe{"block_id", route.IDs.BlockNotFound, false})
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
					if probe.none {
						if answer.Code == http.StatusNotFound {
							t.Fatalf("%s answers 404 %s for a {%s} nothing carries; its IDs say it answers none: %s",
								name, code, probe.param, answer.Body.String())
						}
						continue
					}
					if answer.Code != http.StatusNotFound || code != probe.want.Name() {
						t.Fatalf("%s answers %d %s for a {%s} nothing carries, not the 404 %s its IDs name: %s",
							name, answer.Code, code, probe.param, probe.want.Name(), answer.Body.String())
					}
				}
			})
		}
		if driven == 0 {
			t.Fatal("no /api/v2 route the tour walks resolves an id, so none was driven")
		}
	})
}

type unknownIDRouteProbe struct {
	body   any
	at     func(t *testing.T, database core.QueryerForTest) any
	bearer bool
}

var unknownIDRouteProbes = map[string]unknownIDRouteProbe{
	"PATCH /api/v1/asks/{id}":         {body: map[string]any{"question": "Which way?"}},
	"PUT /api/v1/asks/{id}/asked-of":  {body: map[string]any{"asked_of": "alice"}},
	"PUT /api/v1/asks/{id}/agreement": {body: map[string]any{"answer_event_id": 1, "agreed": true}},
	"POST /api/v1/asks/{id}/resolve":  {body: map[string]any{"kind": "resolved", "reason": "Settled elsewhere."}},
	"PUT /api/v1/me/asks/{id}/snooze": {at: func(t *testing.T, database core.QueryerForTest) any {
		return map[string]any{"snoozed_until": testserver.DatabaseNow(t, database).Add(apitest.PastTheRun).UTC().Format(time.RFC3339)}
	}},
	"PATCH /api/v1/comments/{id}":                            {body: map[string]any{"body": "A remark."}},
	"POST /api/v1/comments/{id}/deliveries":                  {body: map[string]any{"actor": apitest.SessionActor(), "delivery": "btw"}},
	"POST /api/v1/comments/{id}/reply":                       {body: map[string]any{"actor": apitest.SessionActor(), "attempt": 1, "body": "A reply."}, bearer: true},
	"PUT /api/v1/comments/{id}/deliveries/{attempt}/state":   {body: map[string]any{"state": "accepted", "actor": apitest.SessionActor()}, bearer: true},
	"POST /api/v1/comments/{id}/direct-replies":              {body: map[string]any{"actor": apitest.SessionActor(), "attempt": 1, "body": "A reply."}, bearer: true},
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
