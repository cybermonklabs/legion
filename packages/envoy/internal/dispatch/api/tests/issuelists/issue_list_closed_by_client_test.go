//go:build testhooks

package issuelists_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var rosterReads = []struct{ name, target string }{
	{"GET /api/v1/agents", "/api/v1/agents"},
	{"GET /api/v2/agents", "/api/v2/agents"},
	{"GET /api/v1/issues", "/api/v1/issues?route_status=live"},
	{"GET /api/v2/issues", "/api/v2/issues?route_status=live"},
	{"GET /api/v2/projects/{key}/issues", "/api/v2/projects/TEST/issues?route_status=live"},
}

func judgedListingAnswer(t *testing.T, handler http.Handler, ctx context.Context, target, agent string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice").WithContext(ctx)
	request.Header.Set("User-Agent", agent)
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answer <- response
	}()
	return answer
}

func judgedListingLine(t *testing.T, logged *apitest.LogBuffer, agent string) string {
	t.Helper()
	var named []string
	for _, line := range apitest.AccessLines(t, logged) {
		if strings.Contains(line, " user_agent="+agent+" ") {
			named = append(named, line)
		}
	}
	if len(named) != 1 {
		t.Fatalf("the request of %s wrote %d access-log lines, want one:\n%s", agent, len(named), logged.String())
	}
	return named[0]
}

func requireListenerUnavailable(t *testing.T, who string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
		t.Fatalf("%s was answered %d %s, want 503 ENVOY_UNAVAILABLE", who, response.Code, response.Body.String())
	}
}

// A client that leaves a list of agents, or a listing filtered by route_status=live, while its read
// waits on the shared roster fetch is still answered the 503 ENVOY_UNAVAILABLE, but its line says
// 499 and the run writes no level=ERROR and no level=WARN line: the client's leaving is no fault of the listener's.
// The control is a second client waiting on the same fetch that stays: once the fetch's own bound
// (routeRosterTimeout) ends the call the listener never answers, it is answered the same 503 and
// its line says 503, since a listener's silence stays a server fault, and it writes no line of a
// closed request. Each row is one list on a server of its own, over project TEST with one
// issue routed to role:sre, so a listing of issues reads the roster in its judged filter. The route is written
// to the row, as seedRoutedIssues writes its routes, since a PATCH of it would read the roster
// and wait on the held listener. The listener holds its one call (heldRosterListener), and both
// reads wait on that one fetch before the first client goes (issuestest.AwaitRosterWaits), so the leaving
// read ends in readRouteRoster's wait rather than before it. The bound is armed on the server's
// clock, a fake that stands still until the test moves it to the bound once the leaving client
// has been answered, as TestAListenerThatDoesNotAnswerHoldsAReadOnlyForTheFetchBound does.
//
//nolint:paralleltest // its rows swap the default logger (captureDebugLog, logtest.SetDefault).
func TestAListWhoseClientLeftWhileItWaitedOnTheRosterIsLoggedClosed(t *testing.T) {
	for _, listing := range rosterReads {
		t.Run(listing.name, func(t *testing.T) {
			fake := clocktest.New(issuestest.RosterTestStart)
			listenerURL, calls, _ := apitest.HeldRosterListener(t)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listenerURL, Clock: fake})
			(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun, apitest.PastTheRun
			key := apitest.RoutedIssueKey(t, handler, "")
			if _, err := database.Pool.Exec(t.Context(), `update issues set route = 'role:sre' where key = $1`, key); err != nil {
				t.Fatalf("route %s to role:sre: %v", key, err)
			}
			logged := apitest.CaptureDebugLog(t)
			bound := issuestest.RosterTestStart.Add(core.RouteRosterTimeoutForTest)

			const left, stayed = "client-that-left", "client-that-stayed"
			leaving, leave := context.WithCancel(t.Context())
			defer leave()
			leftAnswer := judgedListingAnswer(t, handler, leaving, listing.target, left)
			fake.AwaitArmedAt(t, "the roster fetch's bound", bound)
			apitest.AwaitCalls(t, calls, 1)
			stayedAnswer := judgedListingAnswer(t, handler, t.Context(), listing.target, stayed)
			issuestest.AwaitRosterWaits(t, served, calls, 2)

			leave()
			requireListenerUnavailable(t, "the client that left while it waited on the roster fetch",
				testwait.Receive(t, "the answer to the client that left while it waited on the roster fetch", leftAnswer))
			if line := judgedListingLine(t, logged, left); !strings.Contains(line, fmt.Sprintf(" status=%d ", accesslog.StatusClientClosed)) {
				t.Errorf("the access-log line of the client that left reads %s, want status=%d: a client's leaving is no server fault", line, accesslog.StatusClientClosed)
			}
			if closed := strings.Count(logged.String(), apitest.ClosedByClientLine); closed != 1 {
				t.Errorf("the client that left wrote %d lines of a closed request, want 1:\n%s", closed, logged.String())
			}
			for _, level := range []string{"level=ERROR ", "level=WARN "} {
				if strings.Contains(logged.String(), level) {
					t.Errorf("a client's leaving wrote a line at %s, want none:\n%s", level, logged.String())
				}
			}

			fake.Set(bound)
			requireListenerUnavailable(t, "the client that stayed while the listener did not answer",
				testwait.Receive(t, "the answer to the client that stayed once the roster fetch's bound ran out", stayedAnswer))
			if line := judgedListingLine(t, logged, stayed); !strings.Contains(line, fmt.Sprintf(" status=%d ", http.StatusServiceUnavailable)) {
				t.Errorf("the access-log line of the client that stayed reads %s, want status=%d: the listener's silence is a server fault", line, http.StatusServiceUnavailable)
			}
			if closed := strings.Count(logged.String(), apitest.ClosedByClientLine); closed != 1 {
				t.Errorf("the run wrote %d lines of a closed request, want only the 1 of the client that left:\n%s", closed, logged.String())
			}
		})
	}
}
