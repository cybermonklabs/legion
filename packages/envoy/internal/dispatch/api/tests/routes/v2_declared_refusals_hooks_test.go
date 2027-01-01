//go:build testhooks

package routes_test

import (
	"cmp"
	"crypto/rand"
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

type heldV2Rows struct {
	rows     map[string]core.ApiRouteForTest
	stepless []core.ApiRouteForTest
	first    map[string]testserver.TourStep
	steps    []testserver.TourStep
	refused  []string
}

func readHeldV2Rows() heldV2Rows {
	held := heldV2Rows{rows: map[string]core.ApiRouteForTest{}, first: map[string]testserver.TourStep{}}
	for _, route := range apptest.ReadOnlyTable() {
		if route.Version != core.ApiV2ForTest || !route.Columns || route.AtSecondAddress() || testserver.MadeUp(route) {
			continue
		}
		if core.ApiRouteV2BoundForTest(route) {
			held.rows[route.Method+" "+route.Pattern] = route
		} else {
			held.stepless = append(held.stepless, route)
		}
	}
	for _, step := range testserver.TourSteps() {
		if _, reached := held.rows[step.Route()]; !reached {
			continue
		}
		held.steps = append(held.steps, step)
		if _, seen := held.first[step.Route()]; !seen {
			held.first[step.Route()] = step
		}
	}
	for _, name := range slices.Sorted(maps.Keys(tourRefusals)) {
		if _, stepped := held.first[name]; stepped {
			held.refused = append(held.refused, name)
		}
	}
	return held
}

// Every /api/v2 row of the table has a policy (routeRefusalPolicy), and a request of these tests
// reaches it: by its step of the route tour, which the numbered tests below send, or by
// holdStepless.
func TestEveryV2RowIsHeldToARefusalPolicy(t *testing.T) {
	t.Parallel()
	for _, route := range apptest.ReadOnlyTable() {
		if route.Version == core.ApiV2ForTest && route.Columns && api.RouteRefusalPolicyForTest(route) == nil {
			t.Errorf("%s %s is held to no refusal policy", route.Method, route.Pattern)
		}
	}
	held := readHeldV2Rows()
	var unreached []string
	for _, name := range slices.Sorted(maps.Keys(held.rows)) {
		if _, stepped := held.first[name]; !stepped {
			unreached = append(unreached, name)
		}
	}
	if len(unreached) > 0 {
		t.Errorf("no request of this test reaches %d /api/v2 rows:\n\t%s\nGive each its step of the route tour.",
			len(unreached), strings.Join(unreached, "\n\t"))
	}
	t.Logf("%d rows, %d steps and %d routes of tourRefusals reach them", len(held.rows), len(held.steps), len(held.refused))
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
	for _, route := range held.stepless {
		t.Run(route.Method+" "+route.Pattern, func(t *testing.T) { holdStepless(t, tour, route) })
	}
}

// Every /api/v2 row that the route tour reaches is held to its policy by the requests that reach
// it: each step's own request and the refusals the tour draws of each step (a query key the route
// does not declare, each path value naming no stored object, no credential, and tourRefusals). Each
// request carries a receiver of the violations its writes make (sendHeld), so a handler that writes
// a code its row does not declare, or a layer that writes one the document does not name for its
// row, fails the request's subtest, naming the route, the scope of the write and the code. The
// numbered tests take the steps in turn, each on a route tour of its own, which keeps each of them
// well within the 60-second cap of a Bazel test case.
func TestEveryV2RowsHandlerIsHeldToItsRefusals1(t *testing.T) {
	t.Parallel()
	holdV2Rows(t)
}

func TestEveryV2RowsHandlerIsHeldToItsRefusals2(t *testing.T) {
	t.Parallel()
	holdV2Rows(t)
}

func TestEveryV2RowsHandlerIsHeldToItsRefusals3(t *testing.T) {
	t.Parallel()
	holdV2Rows(t)
}

func TestEveryV2RowsHandlerIsHeldToItsRefusals4(t *testing.T) {
	t.Parallel()
	holdV2Rows(t)
}

func TestEveryV2RowsHandlerIsHeldToItsRefusals5(t *testing.T) {
	t.Parallel()
	holdV2Rows(t)
}

func TestEveryV2RowsHandlerIsHeldToItsRefusals6(t *testing.T) {
	t.Parallel()
	holdV2Rows(t)
}

func TestEveryV2RowsHandlerIsHeldToItsRefusals7(t *testing.T) {
	t.Parallel()
	holdV2Rows(t)
}

func TestEveryV2RowsHandlerIsHeldToItsRefusals8(t *testing.T) {
	t.Parallel()
	holdV2Rows(t)
}

func holdV2Rows(t *testing.T) {
	t.Helper()
	tests := []func(*testing.T){
		TestEveryV2RowsHandlerIsHeldToItsRefusals1,
		TestEveryV2RowsHandlerIsHeldToItsRefusals2,
		TestEveryV2RowsHandlerIsHeldToItsRefusals3,
		TestEveryV2RowsHandlerIsHeldToItsRefusals4,
		TestEveryV2RowsHandlerIsHeldToItsRefusals5,
		TestEveryV2RowsHandlerIsHeldToItsRefusals6,
		TestEveryV2RowsHandlerIsHeldToItsRefusals7,
		TestEveryV2RowsHandlerIsHeldToItsRefusals8,
	}
	part, held := partOfWalk(t, tests), readHeldV2Rows()
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
	for index := part; index < len(held.steps); index += len(tests) {
		step := held.steps[index]
		t.Run(step.NameMethod(), func(t *testing.T) { holdStep(t, tour, held.rows[step.Route()], step) })
	}
	for index := part; index < len(held.refused); index += len(tests) {
		name := held.refused[index]
		for _, refusal := range tourRefusals[name] {
			t.Run(name+": "+refusal.Name, func(t *testing.T) {
				tour, setup := held.first[name].SetupMethod(t, tour)
				refuseHeld(t, tour, held.rows[name], refusal.Change(t, tour, setup), refusal.Code)
			})
		}
	}
}

func holdStepless(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest) {
	setup := testserver.TourRequest{Path: map[string]string{"key": tour.Project(t)}, As: testserver.TourPerson("alice")}
	if route.Method != http.MethodGet {
		setup.Body = map[string]any{}
	}
	limited := func(says func(token, jkt string)) func(*testserver.TourRequest) {
		return func(request *testserver.TourRequest) {
			caller, token := testserver.NewBrokerCaller(t), "a-stepless-row-token-"+rand.Text()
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

// TestTheSettingsOfAServerChangeNoRefusalPolicy: the servers of a process share the refusal policy of
// each route of the table, so a row may state no refusal that one server has and another has not.
func TestTheSettingsOfAServerChangeNoRefusalPolicy(t *testing.T) {
	t.Parallel()
	derived := func(options testserver.TestServerOptions) map[string][2]apicode.Set {
		_, _, _, served := testserver.NewRegisteredTestServer(t, options)
		policies := map[string][2]apicode.Set{}
		note := func(name string, route core.ApiRouteForTest) {
			if policy := api.RouteRefusalPolicyForTest(route); policy != nil {
				policies[name] = [2]apicode.Set{policy.HandlerCodes, policy.LayerCodes}
			}
		}
		for _, route := range api.ServerRoutesForTest(served) {
			note(route.Method+" "+route.Pattern, route)
			for _, entry := range route.Entries {
				note(route.Method+" "+route.Pattern+" as "+entry.Name, entry.Route)
			}
		}
		return policies
	}
	plain := derived(testserver.TestServerOptions{})
	other := derived(testserver.TestServerOptions{
		TestHooks: true, RecipientsAtCommit: true, Relay: true, IdentityCacheOff: true, PrepareOpenAPI: true,
		ServedOrigins: []string{"https://dispatch.example"}, EnvoyURL: "http://127.0.0.1:1",
	})
	if len(plain) < 300 {
		t.Fatalf("the table holds %d routes with a refusal policy, want each route of /api/v2", len(plain))
	}
	for name, policy := range plain {
		if other[name] != policy {
			t.Errorf("%s has the refusal policy %v on one server and %v on another", name, policy, other[name])
		}
	}
}
