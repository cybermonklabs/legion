//go:build testhooks

package callerfixture

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = callerWriteRows.Add("callerWriteRows", map[string]CallerWrite{
	"POST /api/internal/access/logins": func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		return CallerSend{Target: "/api/internal/access/logins", Body: map[string]any{"session": "an-agent-with-a-new-login",
			"person": "alice", "projects": []string{tour.Project(t)}, "project_scope": "named"}}
	},
	"POST /api/v2/agents/{session_id}/envoy-tokens": func(_ *testing.T, _ *testserver.RouteTour) CallerSend {
		return CallerSend{Target: "/api/v2/agents/" + apitest.TourSession + "/envoy-tokens"}
	},
	"POST /api/v2/session-moves": func(_ *testing.T, _ *testserver.RouteTour) CallerSend {
		return CallerSend{Target: "/api/v2/session-moves", Body: map[string]any{"sandbox_uid": callerSessionMoveSandbox, "registration_proof": "callers-proof"}}
	},
	"POST /api/v2/session-moves/assign": func(_ *testing.T, _ *testserver.RouteTour) CallerSend {
		return CallerSend{Target: "/api/v2/session-moves/assign", Body: map[string]any{"session_id": apitest.TourSession,
			"sandbox_uid": callerSessionMoveSandbox, "person": "alice", "generation": "2026-12-21T14:25:00Z"}}
	},
	"POST /api/v2/session-moves/consume": func(_ *testing.T, _ *testserver.RouteTour) CallerSend {
		return CallerSend{Target: "/api/v2/session-moves/consume", Body: map[string]any{"session_id": apitest.TourSession,
			"sandbox_uid": callerSessionMoveSandbox, "person": "alice"}}
	},
})
