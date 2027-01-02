package envoy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

// StoppedAnswerRegistration asks the session's registry route, or the role's route where it names a
// role, for the stopped answer view. It answers the registration the listener names, ErrNotFound for
// a 404 alone, and ErrUnavailable for every other refusal, the 409 with the code still_registered
// among them, and for an answer that names no session, no principal or another session than the one
// asked.
func TestAStoppedAnswerRegistrationReadIsNotFoundForA404Alone(t *testing.T) {
	const role = "legion-infra-infra-1-implementer"
	named := listenerwire.StoppedAnswerRegistration{SessionID: "s1", Principal: "person:ada@example.com"}
	for _, row := range []struct {
		name, session, role, path, body string
		status                          int
		notFound, unavailable           bool
	}{
		{"the worker of a stopped session", "s1", "", "/v1/registry/s1", `{"session_id":"s1","principal":"person:ada@example.com"}`, http.StatusOK, false, false},
		{"the stopped worker of a role", "", role, "/v1/roles/" + role, `{"session_id":"s1","principal":"person:ada@example.com"}`, http.StatusOK, false, false},
		{"a route with no stopped worker", "s1", "", "/v1/registry/s1", `{"error":"the route has no stopped answer worker"}`, http.StatusNotFound, true, false},
		{"a role with no stopped worker", "", role, "/v1/roles/" + role, `{"error":"the route has no stopped answer worker"}`, http.StatusNotFound, true, false},
		{"a worker that is still registered", "s1", "", "/v1/registry/s1", `{"code":"still_registered","error":"the stopped answer worker still has a registration"}`, http.StatusConflict, false, true},
		{"a role with a live holder", "", role, "/v1/roles/" + role, `{"error":"the role has a live holder"}`, http.StatusConflict, false, true},
		{"a read that is not Dispatch's", "s1", "", "/v1/registry/s1", `{"error":"only Dispatch can read a route's stopped answer registration"}`, http.StatusForbidden, false, true},
		{"an answer naming another session", "s1", "", "/v1/registry/s1", `{"session_id":"s2","principal":"person:ada@example.com"}`, http.StatusOK, false, true},
		{"an answer naming no principal", "s1", "", "/v1/registry/s1", `{"session_id":"s1","principal":""}`, http.StatusOK, false, true},
		{"an answer naming no session", "", role, "/v1/roles/" + role, `{"session_id":"","principal":"person:ada@example.com"}`, http.StatusOK, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != row.path || r.URL.Query().Get("view") != listenerwire.StoppedAnswerRegistrationView {
					t.Errorf("the read asked %s %s, want GET %s?view=%s", r.Method, r.URL.RequestURI(), row.path, listenerwire.StoppedAnswerRegistrationView)
					w.WriteHeader(http.StatusTeapot)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(row.status)
				_, _ = w.Write([]byte(row.body))
			}))
			defer listener.Close()
			got, err := New(listener.URL).StoppedAnswerRegistration(context.Background(), row.session, row.role)
			if !row.notFound && !row.unavailable {
				if err != nil || !reflect.DeepEqual(got, named) {
					t.Fatalf("the read answered %d %s gave %+v, %v; want %+v", row.status, row.body, got, err, named)
				}
				return
			}
			if err == nil || !reflect.DeepEqual(got, listenerwire.StoppedAnswerRegistration{}) {
				t.Fatalf("the read answered %d %s gave %+v, %v; want an error and no registration", row.status, row.body, got, err)
			}
			if errors.Is(err, ErrNotFound) != row.notFound || errors.Is(err, ErrUnavailable) != row.unavailable {
				t.Errorf("the read answered %d %s gave %v; want ErrNotFound %v and ErrUnavailable %v", row.status, row.body, err, row.notFound, row.unavailable)
			}
		})
	}
}
