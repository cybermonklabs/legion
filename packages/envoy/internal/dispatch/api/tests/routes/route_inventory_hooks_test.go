//go:build testhooks

package routes_test

import (
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var stateReadTourWrites = map[string]int{
	"PUT /api/v2/projects/{key}/legion/check-in":              1,
	"PUT /api/v2/projects/{key}/legion/state-reads/{request}": 2,
}

func sendTourContractRequest(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest, request testserver.TourRequest) *httptest.ResponseRecorder {
	t.Helper()
	name := route.Method + " " + route.Pattern
	want := stateReadTourWrites[name]
	if want == 0 {
		return tour.Send(t, route, request, "")
	}
	registry := api.ServerDepsForTest(tour.Served).Metrics
	auth := testserver.AuthCounts(t, registry)
	since := tour.Statements.Mark()
	response := tour.Send(t, route, request, "")
	testserver.RequireAuthMoved(t, name, auth, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{
		core.AuthBrokerTokenForTest: 1,
	})
	project := request.Path["key"]
	reads := tour.Statements.Count(since, "join legion_state_read_requests r", project)
	writes := tour.Statements.Count(since, "update legion_state_read_requests", project)
	if route.Resource == "check-in" {
		if writes := tour.Statements.Count(since, "insert into legion_daemon_check_ins", project); writes != 1 {
			t.Errorf("%s renewed the daemon lease %d times, want one", name, writes)
		}
	}
	if reads != want || writes != want {
		t.Errorf("%s checked the generation %d times and updated the request %d times, want %d of each", name, reads, writes, want)
	}
	return response
}

// TestEveryResolvingIDRouteAnswersTheNotFoundItNames drives every composed route that resolves an
// id (everyResolvingIDRouteAnswersTheNotFoundItNames).
func TestEveryResolvingIDRouteAnswersTheNotFoundItNames(t *testing.T) {
	t.Parallel()
	EveryResolvingIDRouteAnswersTheNotFoundItNames(t, composed(t))
}
