//go:build testhooks

package conversations_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

// A listener that narrows the interest read by subject= but ignores the session read's ids=, as
// the listeners before ids= do, answers the session read with its whole list, which holds a
// session no interest row named. The subscriber list refuses that answer 503 ENVOY_UNAVAILABLE,
// lists nobody, and the listener client logs its Error line naming that session, rather than list
// a session the read did not ask about. Nothing here opens a database.
func TestASubscriberListFromAListenerThatIgnoresIdsIsRefused(t *testing.T) {
	t.Parallel()
	const (
		legacyTopic  = "notifications.dispatch.issue.TEST-1.>"
		projectTopic = "notifications.dispatch.issue.TEST.TEST-1.>"
		wantSubject  = "notifications.dispatch.issue.TEST-1.marker"
		wantProject  = "notifications.dispatch.issue.TEST.TEST-1.marker"
	)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/interests/":
			rows := []listenerwire.InterestRow{
				{Interest: listenerwire.Interest{SessionID: "stopped", Stopped: true, Topics: []string{legacyTopic}}, LastSeen: 1700000100000},
			}
			switch subject := r.URL.Query().Get("subject"); subject {
			case wantSubject:
			case wantProject:
				rows = append(rows, listenerwire.InterestRow{Interest: listenerwire.Interest{SessionID: "live", MachineID: "test-machine", Topics: []string{projectTopic}}})
			default:
				t.Errorf("listener received subject %q, want %q or %q", subject, wantSubject, wantProject)
			}
			core.WriteJSON(w, http.StatusOK, rows)
		case "GET /v1/sessions":
			core.WriteJSON(w, http.StatusOK, []listenerwire.SessionInfo{
				{SessionID: "live", Title: "planner", LastSeen: 1800000000000},
				{SessionID: "elsewhere", Title: "another issue's follower", LastSeen: 1800000000001},
			})
		default:
			t.Errorf("unexpected listener request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	socket, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for fake Envoy: %v", err)
	}
	listener := httptest.NewUnstartedServer(handler)
	_ = listener.Listener.Close()
	listener.Listener = socket
	listener.Start()
	testcleanup.Add(t, listener.Close)

	var logs logtest.Buffer
	s := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Envoy: envoy.New(listener.URL, envoy.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))}})
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/TEST-1/subscribers", nil)
	rows, ok := api.ServerSubscribersOfForTest(s, response, request, issues.IssueSubjectsForTest("TEST", "TEST-1")...)
	if ok || rows != nil {
		t.Fatalf("subscribersOf of a listener that ignores ids = %+v, %v, want no list", rows, ok)
	}
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "ENVOY_UNAVAILABLE" {
		t.Fatalf("status=%d body=%s, want 503 ENVOY_UNAVAILABLE", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "elsewhere") {
		t.Errorf("the refusal's body names a session the read did not ask for: %s", response.Body.String())
	}
	if _, found := logtest.LineWhere(logtest.JSONLines(t, logs.String()), func(line map[string]any) bool {
		return line["level"] == "ERROR" && line["route"] == "GET /v1/sessions" && line["session"] == "elsewhere"
	}); !found {
		t.Fatalf("the listener client logged no Error line naming the session it did not ask for:\n%s", logs.String())
	}
}
