//go:build testhooks

package routes_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(routesNoSeedAnswers, "routesNoSeedAnswers", map[string]string{
	"GET /api/v2/credential-grants":   "the agent-secrets broker",
	"GET /api/v2/credential-requests": "the agent-secrets broker",
	"GET /api/v2/machine-logins":      "the agent-secrets broker",
	"GET /api/v2/me/signins":          "the agent-secrets broker",
})

var _ = apitest.AddRows(callerUnadmitted, "callerUnadmitted", map[string]string{
	"POST /api/v2/session-moves":         callerNoBoxSession,
	"POST /api/v2/session-moves/consume": callerNoBoxSession,
	"POST /api/v2/session-moves/assign":  "an assignment reads the session's owner from the Envoy listener's registration of the session (sessionMoveRegistryOwner), which no world's listener serves",
})

var _ = apitest.AddRows(callerWriteRows, "callerWriteRows", map[string]callerWrite{
	"POST /api/v2/session-moves": func(_ *testing.T, _ *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v2/session-moves", body: map[string]any{"sandbox_uid": callerSessionMoveSandbox, "registration_proof": "callers-proof"}}
	},
	"POST /api/v2/session-moves/assign": func(_ *testing.T, _ *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v2/session-moves/assign", body: map[string]any{"session_id": apitest.TourSession,
			"sandbox_uid": callerSessionMoveSandbox, "person": "alice", "generation": "2026-12-21T14:25:00Z"}}
	},
	"POST /api/v2/session-moves/consume": func(_ *testing.T, _ *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v2/session-moves/consume", body: map[string]any{"session_id": apitest.TourSession,
			"sandbox_uid": callerSessionMoveSandbox, "person": "alice"}}
	},
})

const callerNoBoxSession = "a session move is reserved by a session's own box sign-in token alone, the reservation a consumption needs, and no caller of these worlds presents one"

const callerSessionMoveSandbox = "0b5c3a8e-1f2d-4c6b-9a7e-3d2f1e0c9b8a"
