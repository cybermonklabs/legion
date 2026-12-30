//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/testwait"
)

func agentsListAnswer(t *testing.T, handler http.Handler, ctx context.Context, agent string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/agents", nil, "alice").WithContext(ctx)
	request.Header.Set("User-Agent", agent)
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answer <- response
	}()
	return answer
}

func accessLineField(line, name string) string {
	var members map[string]json.RawMessage
	if json.Unmarshal([]byte(line), &members) == nil {
		var text string
		if json.Unmarshal(members[name], &text) == nil {
			return text
		}
		return string(members[name])
	}
	_, after, found := strings.Cut(line, " "+name+"=")
	if !found {
		return ""
	}
	value, _, _ := strings.Cut(after, " ")
	return value
}

func faultLines(logged string) []string {
	var faults []string
	for _, line := range accesslogtest.Lines(logged) {
		if strings.HasPrefix(accessLineField(line, "status"), "5") {
			faults = append(faults, line)
		}
	}
	return faults
}

func agentsListLine(t *testing.T, logged *apitest.LogBuffer, agent string) (line string, status int) {
	t.Helper()
	var named []string
	for _, line := range apitest.RouteLines(t, logged, http.MethodGet, "/api/v1/agents") {
		if accessLineField(line, "user_agent") == agent {
			named = append(named, line)
		}
	}
	if len(named) != 1 {
		t.Fatalf("the request of %s wrote %d access-log lines, want one:\n%s", agent, len(named), logged.String())
	}
	status, err := strconv.Atoi(accessLineField(named[0], "status"))
	if err != nil {
		t.Fatalf("the access-log line %q names no status: %v", named[0], err)
	}
	return named[0], status
}

// A client that leaves GET /api/v1/agents while its read waits on the shared roster fetch is
// logged 499, and no line of the run says 5xx; another reader waiting on the same fetch still
// gets the roster once the listener answers. The listener holds its one call until the test
// releases it (heldRosterListener), and both reads wait on that one fetch before the first
// client goes (awaitRosterWaits), so the leaving read ends in readRouteRoster's wait rather than
// before it. The server's clock stands still (clocktest.Held), so no fetch bound or listener
// window ends the held call in place of the client.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestAnAgentsListWhoseClientLeftWhileItWaitedIsLoggedClosed(t *testing.T) {
	listenerURL, calls, release := apitest.HeldRosterListener(t)
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listenerURL, Clock: clocktest.Held()})
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun
	logged := apitest.CaptureLog(t)

	const left, waited = "client-that-left", "client-that-waited"
	leaving, leave := context.WithCancel(t.Context())
	defer leave()
	leftAnswer := agentsListAnswer(t, handler, leaving, left)
	apitest.AwaitCalls(t, calls, 1)
	waitedAnswer := agentsListAnswer(t, handler, t.Context(), waited)
	awaitRosterWaits(t, served, calls, 2)

	leave()
	testwait.Receive(t, "the answer to the client that left while it waited on the roster fetch", leftAnswer)
	release()
	patient := testwait.Receive(t, "the answer to the client that waited, once the listener answered", waitedAnswer)
	if patient.Code != http.StatusOK || !strings.Contains(patient.Body.String(), `"session_id":"ses-sre"`) {
		t.Fatalf("the reader that waited on the same fetch answered %d %s, want 200 with the roster's ses-sre", patient.Code, patient.Body.String())
	}

	if line, status := agentsListLine(t, logged, left); status != accesslog.StatusClientClosed {
		t.Errorf("the access-log line of the client that left reads status=%d, want %d: a client's leaving is no server fault\n%s", status, accesslog.StatusClientClosed, line)
	}
	if line, status := agentsListLine(t, logged, waited); status != http.StatusOK {
		t.Errorf("the access-log line of the client that waited reads status=%d, want 200\n%s", status, line)
	}
	if faults := faultLines(logged.String()); len(faults) > 0 {
		t.Errorf("a client's leaving wrote %d access-log lines of a 5xx, want none:\n%s", len(faults), strings.Join(faults, "\n"))
	}
}

// The control of TestAnAgentsListWhoseClientLeftWhileItWaitedIsLoggedClosed: a client that stays
// while the listener does not answer is answered 503 ENVOY_UNAVAILABLE once the fetch's own bound
// (routeRosterTimeout) ends the call, and its line says 503, not 499: a listener's silence stays a
// server fault. The bound is armed on the server's clock, a fake the test moves to it once the call
// has reached the listener, as TestAListenerThatDoesNotAnswerHoldsAReadOnlyForTheFetchBound does.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestAnAgentsListWhoseListenerTimedOutIsStillLogged503(t *testing.T) {
	fake := clocktest.New(rosterTestStart)
	listenerURL, calls, _ := apitest.HeldRosterListener(t)
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listenerURL, Clock: fake})
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun, apitest.PastTheRun
	logged := apitest.CaptureLog(t)
	bound := rosterTestStart.Add(core.RouteRosterTimeoutForTest)

	const stayed = "client-that-stayed"
	answer := agentsListAnswer(t, handler, t.Context(), stayed)
	fake.AwaitArmedAt(t, "the roster fetch's bound", bound)
	apitest.AwaitCalls(t, calls, 1)
	fake.Set(bound)
	response := testwait.Receive(t, "the answer to a live client once the roster fetch's bound ran out", answer)
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
		t.Fatalf("a live client whose listener did not answer was answered %d %s, want 503 ENVOY_UNAVAILABLE", response.Code, response.Body.String())
	}
	if line, status := agentsListLine(t, logged, stayed); status != http.StatusServiceUnavailable {
		t.Errorf("the access-log line of a live client whose listener did not answer reads status=%d, want 503: the listener's silence is a server fault\n%s", status, line)
	}
}

// A client that resets its connection before the answer's last flush is logged 499 through the
// caller's writer, which wraps the access log on every route: the flush's error passes up through
// it. The answer is one byte past what net/http holds back, so only that last flush meets the
// closed connection.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestAnAnswerWhoseClientLeftBeforeItsLastFlushIsLoggedClosed(t *testing.T) {
	logged := apitest.CaptureLog(t)
	const path, heldBack = "/test/last-flush", 2048
	reading, ended := make(chan struct{}, 1), make(chan struct{}, 1)
	served := api.NameCaller(accesslog.HandlerFunc(path, func(w http.ResponseWriter, r *http.Request) {
		reading <- struct{}{}
		<-r.Context().Done()
		if _, err := w.Write(make([]byte, heldBack+1)); err != nil {
			t.Errorf("write the answer: %v, want the connection's end met by the last flush alone", err)
		}
	}, nil))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { ended <- struct{}{} }()
		served(w, r)
	}))
	defer server.Close()

	connection, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	client, ok := connection.(*net.TCPConn)
	if !ok {
		t.Fatalf("the client's connection is a %T, want a TCP connection it can reset", connection)
	}
	if _, err := fmt.Fprintf(client, "GET %s HTTP/1.1\r\nHost: example.com\r\n\r\n", path); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the handler to read the request", reading)
	if err := client.SetLinger(0); err != nil {
		t.Fatal(err)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the answer to end", ended)

	line := apitest.OneRouteLine(t, logged, http.MethodGet, path)
	if accessLineField(line, "status") != strconv.Itoa(accesslog.StatusClientClosed) || accessLineField(line, "aborted") != "" {
		t.Errorf("the access-log line reads %q, want status=%d and no aborted", line, accesslog.StatusClientClosed)
	}
	if faults := faultLines(logged.String()); len(faults) > 0 {
		t.Errorf("a client's leaving wrote %d access-log lines of a 5xx, want none:\n%s", len(faults), strings.Join(faults, "\n"))
	}
}
