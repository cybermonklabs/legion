//go:build testhooks

package routes_test

import (
	"cmp"
	"crypto/rand"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

const heldGroups = 4

// Every /api/v2 row of the table has a policy (routeRefusalPolicy) and is held to it by the
// requests that reach it. Those of a row in the problem form are each step's own request and the refusals the tour draws of each step (a
// query key the route does not declare, each path value naming no stored object, no credential,
// and tourRefusals). Each request carries a receiver of the violations its writes make (sendHeld),
// so a handler that writes a code its row does not declare, or a layer that writes one the
// document does not name for its row, fails the request's subtest, naming the route, the scope of
// the write and the code. A row in the problem form that no request reaches fails too. The requests
// run in heldGroups subtests beside each other, each on a route tour of its own, which keeps the
// case within the 60-second cap of a Bazel test case. The route tour has no step for a row in the
// plain form, so holdPlainRow sends each of those rows its requests.
func TestEveryV2RowsHandlerIsHeldToItsRefusals(t *testing.T) {
	t.Parallel()
	rows := map[string]core.ApiRouteForTest{}
	var plain []core.ApiRouteForTest
	for _, route := range apptest.ReadOnlyTable() {
		if route.Version != core.ApiV2ForTest || !route.Columns {
			continue
		}
		if api.RouteRefusalPolicyForTest(route) == nil {
			t.Errorf("%s %s is held to no refusal policy", route.Method, route.Pattern)
		}
		if route.AtSecondAddress() {
			continue
		}
		if core.ApiRouteV2BoundForTest(route) {
			rows[route.Method+" "+route.Pattern] = route
		} else {
			plain = append(plain, route)
		}
	}
	first := map[string]testserver.TourStep{}
	var steps []testserver.TourStep
	for _, step := range testserver.TourSteps() {
		if _, held := rows[step.Route()]; !held {
			continue
		}
		steps = append(steps, step)
		if _, seen := first[step.Route()]; !seen {
			first[step.Route()] = step
		}
	}
	var unreached []string
	for _, name := range slices.Sorted(maps.Keys(rows)) {
		if _, stepped := first[name]; !stepped {
			unreached = append(unreached, name)
		}
	}
	if len(unreached) > 0 {
		t.Errorf("no request of this test reaches %d /api/v2 rows in the problem form:\n\t%s\nGive each its step of the route tour.",
			len(unreached), strings.Join(unreached, "\n\t"))
	}
	var refused []string
	for _, name := range slices.Sorted(maps.Keys(tourRefusals)) {
		if _, held := first[name]; held {
			refused = append(refused, name)
		}
	}
	t.Logf("%d rows in the problem form, %d steps and %d routes of tourRefusals reach them", len(rows), len(steps), len(refused))

	t.Run("the rows in the plain form", func(t *testing.T) {
		t.Parallel()
		tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
		for _, route := range plain {
			t.Run(route.Method+" "+route.Pattern, func(t *testing.T) { holdPlainRow(t, tour, route) })
		}
	})
	for group := range heldGroups {
		t.Run(fmt.Sprintf("group %d of %d", group+1, heldGroups), func(t *testing.T) {
			t.Parallel()
			if len(steps) == 0 {
				return
			}
			tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
			for index := group; index < len(steps); index += heldGroups {
				step := steps[index]
				t.Run(step.NameMethod(), func(t *testing.T) { holdStep(t, tour, rows[step.Route()], step) })
			}
			for index := group; index < len(refused); index += heldGroups {
				name := refused[index]
				for _, refusal := range tourRefusals[name] {
					t.Run(name+": "+refusal.Name, func(t *testing.T) {
						tour, setup := first[name].SetupMethod(t, tour)
						refuseHeld(t, tour, rows[name], refusal.Change(t, tour, setup), refusal.Code)
					})
				}
			}
		})
	}
}

func holdPlainRow(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest) {
	setup := testserver.TourRequest{Path: map[string]string{"key": tour.Project(t)}, As: testserver.TourPerson("alice")}
	if route.Method != http.MethodGet {
		setup.Body = map[string]any{}
	}
	limited := func(says func(token, jkt string)) func(*testserver.TourRequest) {
		return func(request *testserver.TourRequest) {
			caller, token := testserver.NewBrokerCaller(t), "a-plain-row-token-"+rand.Text()
			says(token, caller.Jkt)
			request.As = testserver.TourCaller{Token: token, Broker: caller}
		}
	}
	refused := 0
	for _, sent := range []struct {
		name   string
		change func(*testserver.TourRequest)
	}{
		{"its own request", func(*testserver.TourRequest) {}},
		{"a past time", func(request *testserver.TourRequest) {
			request.Query = apitest.WithQueryValue(request.Query, core.AsOfParameter, "2026-01-01T00:00:00Z")
		}},
		{"an undeclared query key", func(request *testserver.TourRequest) {
			request.Query = apitest.WithQueryValue(request.Query, "zz_undeclared", "1")
		}},
		{"a key that is no project key", func(request *testserver.TourRequest) { request.Path = map[string]string{"key": "no key"} }},
		{"a project that does not exist", func(request *testserver.TourRequest) { request.Path = map[string]string{"key": "NOPE"} }},
		{"a body that is no object", func(request *testserver.TourRequest) { request.Body = []string{"no object"} }},
		{"a body cut short", func(request *testserver.TourRequest) { request.Body = iotest.ErrReader(io.ErrUnexpectedEOF) }},
		{"no credential", func(request *testserver.TourRequest) { request.As = testserver.TourCaller{} }},
		{"a read-only token", limited(func(token, jkt string) { tour.BrokerTokens.Says(token, apitest.ReadOnlyToken(jkt)) })},
		{"a results-only token", limited(func(token, jkt string) {
			tour.BrokerTokens.Says(token, apitest.ResultsOnlyToken(jkt, setup.Path["key"]))
		})},
		{"a deploys-only token", limited(func(token, jkt string) { tour.BrokerTokens.Says(token, apitest.DeploysOnlyToken(jkt)) })},
		{"the Legion publisher's token", limited(func(token, jkt string) {
			answer := apitest.ReadOnlyToken(jkt)
			answer.Service = core.LegionPublisherService
			tour.BrokerTokens.Says(token, answer)
		})},
		{"a service's token", limited(func(token, jkt string) { tour.BrokerTokens.Says(token, apitest.ServiceOnlyToken(jkt)) })},
	} {
		request := setup
		sent.change(&request)
		t.Run(sent.name, func(t *testing.T) {
			if response := sendHeld(t, tour, route, request); response.Code >= http.StatusBadRequest {
				refused++
			}
		})
	}
	if refused == 0 {
		t.Errorf("no request of this test is refused by %s %s", route.Method, route.Pattern)
	}
}

func holdStep(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest, step testserver.TourStep) {
	tour, setup := step.SetupMethod(t, tour)
	t.Run("its own request", func(t *testing.T) {
		if response := sendHeld(t, tour, route, setup); response.Code != step.Status {
			t.Errorf("answered %d %s, want %d", response.Code, response.Body.String(), step.Status)
		}
	})
	t.Run("an undeclared query key", func(t *testing.T) {
		request := setup
		request.Query = apitest.WithQueryValue(request.Query, "zz_undeclared", "1")
		sendHeld(t, tour, route, request)
	})
	for _, missing := range step.Missing {
		t.Run("{"+missing.Param+"} naming no stored object", func(t *testing.T) {
			refuseHeld(t, tour, route, missing.Naming(t, tour, route, setup), missing.Code)
		})
	}
	if route.Caller.Kind != core.CallerNoneForTest {
		t.Run("no credential", func(t *testing.T) {
			request := setup
			request.As = testserver.TourCaller{}
			refuseHeld(t, tour, route, request, cmp.Or(step.NoCredential, apicode.NoIdentity))
		})
	}
}

func refuseHeld(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest, request testserver.TourRequest, want apicode.Code) {
	t.Helper()
	response := sendHeld(t, tour, route, request)
	if code, _ := testserver.RefusalOf(t, response); code != want.Name() || response.Code != want.Status() {
		t.Errorf("answered %d %s, want %d %s", response.Code, response.Body.String(), want.Status(), want.Name())
	}
}

func sendHeld(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest, request testserver.TourRequest) *httptest.ResponseRecorder {
	t.Helper()
	var heard struct {
		sync.Mutex
		violations []apirefusal.Violation
	}
	sending := tour.Request(t, route, request, "")
	sending = sending.WithContext(apirefusal.WithViolationReport(sending.Context(), func(violation apirefusal.Violation) {
		heard.Lock()
		defer heard.Unlock()
		heard.violations = append(heard.violations, violation)
	}))
	response := tour.Serve(sending)
	heard.Lock()
	defer heard.Unlock()
	for _, violation := range heard.violations {
		t.Errorf("%s: the %s wrote %s: %s", violation.Route, violation.Scope, violation.Code, violation.Detail)
	}
	return response
}
