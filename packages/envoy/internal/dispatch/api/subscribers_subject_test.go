package api

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/listenerwire"
)

// Dispatch asks the listener for matching rows but still filters the answer itself. The stopped
// session has a persisted interest and no session registration, so it is listed as not live.
func TestSubscribersReadTheSameListFromAListenerThatFiltersAndOneThatDoesNot(t *testing.T) {
	t.Parallel()
	const (
		legacyTopic   = "notifications.dispatch.issue.TEST-1.>"
		projectTopic  = "notifications.dispatch.issue.TEST.TEST-1.>"
		otherTopic    = "notifications.dispatch.issue.TEST.TEST-2.>"
		wantSubject   = "notifications.dispatch.issue.TEST-1.marker"
		wantProject   = "notifications.dispatch.issue.TEST.TEST-1.marker"
		liveHeartbeat = 1800000000000
		stoppedSeen   = 1700000100000
	)
	interests := []listenerwire.InterestRow{
		{Interest: listenerwire.Interest{SessionID: "stopped", Stopped: true, Topics: []string{legacyTopic, otherTopic}}, LastSeen: stoppedSeen},
		{Interest: listenerwire.Interest{SessionID: "live", MachineID: "test-machine", Topics: []string{projectTopic}}},
		{Interest: listenerwire.Interest{SessionID: "other", MachineID: "test-machine", Topics: []string{otherTopic}}},
	}
	read := func(filters bool) []subscriber {
		t.Helper()
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "GET /v1/interests/":
				rows := interests
				if filters {
					if got := r.URL.Query().Get("subject"); got != wantSubject && got != wantProject {
						t.Errorf("listener received subject %q, want %q or %q", got, wantSubject, wantProject)
					} else {
						rows = interests[:2]
					}
				}
				WriteJSON(w, http.StatusOK, rows)
			case "GET /v1/sessions":
				WriteJSON(w, http.StatusOK, []listenerwire.SessionInfo{{SessionID: "live", Title: "planner", LastSeen: liveHeartbeat}})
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

		database := storetest.Open(t)
		key := createTestIssue(t, newSubscribersHandler(t, database, ""), "TEST", "one subscription topic")
		response := dispatchRequest(t, newSubscribersHandler(t, database, listener.URL), http.MethodGet, "/api/v1/issues/"+key+"/subscribers", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("subscribers: status %d: %s", response.Code, response.Body.String())
		}
		return decodeBody[[]subscriber](t, response)
	}

	whole, filtered := read(false), read(true)
	if !reflect.DeepEqual(filtered, whole) {
		t.Fatalf("filtered listener gives %+v, whole-list listener gives %+v", filtered, whole)
	}
	want := []subscriber{
		{SessionID: "live", Title: "planner", Live: true, State: envoy.StateLive, LastSeen: liveHeartbeat, Topics: []string{projectTopic}, Removable: true},
		{SessionID: "stopped", Live: false, LastSeen: stoppedSeen, Topics: []string{legacyTopic}, Removable: true},
	}
	if !reflect.DeepEqual(whole, want) {
		t.Fatalf("subscribers = %+v, want %+v", whole, want)
	}
}
