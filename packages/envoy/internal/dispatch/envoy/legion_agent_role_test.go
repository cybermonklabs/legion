package envoy

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLegionAgentRoleDistinguishesAbsenceFromAnUnreadRegistry(t *testing.T) {
	t.Parallel()
	const token = "legion-private-priv-42-tester"
	for _, tc := range []struct {
		name, body string
		status     int
		wantRole   string
		wantErr    error
	}{
		{"stopped agent", `{"session_id":"ses-example","legion_project":"private","issue":"PRIV-42","role":"tester","role_token":"legion-private-priv-42-tester","title":"Legion tester","harness":"omp","started_at":"2026-10-26T03:15:00Z","recorded_at":"2026-10-26T03:15:00Z","replaced_by":null,"replaced_at":null,"live":false,"answering":false}`, http.StatusOK, token, nil},
		{"not registered", `{"error":"unknown legion agent ses-example"}`, http.StatusNotFound, "", ErrNotFound},
		{"marked absence with different wording", `{"code":"legion_agent_not_found","error":"no visible registry entry"}`, http.StatusNotFound, "", ErrNotFound},
		{"unrelated marked error with legacy wording", `{"code":"route_not_found","error":"unknown legion agent ses-example"}`, http.StatusNotFound, "", ErrUnavailable},
		{"absence marker with an unavailable status", `{"code":"legion_agent_not_found","error":"still loading"}`, http.StatusServiceUnavailable, "", ErrUnavailable},
		{"another session named in the refusal", `{"error":"unknown legion agent ses-other"}`, http.StatusNotFound, "", ErrUnavailable},
		{"route unavailable", `404 page not found`, http.StatusNotFound, "", ErrUnavailable},
		{"registry unavailable", `{"error":"envoy: the legion agent registry did not answer"}`, http.StatusServiceUnavailable, "", ErrUnavailable},
		{"record could not be decoded", `{"error":"not a registry entry"}`, http.StatusInternalServerError, "", ErrUnavailable},
		{"malformed reply", `{`, http.StatusOK, "", ErrUnavailable},
		{"missing role", `{"session_id":"ses-example"}`, http.StatusOK, "", ErrUnavailable},
		{"session ID refused", `{"error":"session_id is invalid"}`, http.StatusBadRequest, "", ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.RequestURI() != "/v1/legion/agents/sessions/ses-example" {
					t.Errorf("request = %s %s, want GET /v1/legion/agents/sessions/ses-example", r.Method, r.URL.RequestURI())
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer listener.Close()

			role, err := New(listener.URL).LegionAgentRole(t.Context(), "ses-example")
			if role != tc.wantRole || !errors.Is(err, tc.wantErr) || (tc.wantErr == ErrUnavailable && errors.Is(err, ErrNotFound)) {
				t.Errorf("LegionAgentRole = (%q, %v), want (%q, %v)", role, err, tc.wantRole, tc.wantErr)
			}
		})
	}
}
