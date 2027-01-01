//go:build testhooks

package callerfixture

import (
	"maps"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = callerWriteRows.Add("callerWriteRows", map[string]CallerWrite{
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
	"PUT /api/internal/session-moves/{session_id} (reserved)": callerSessionMoveStep("reservation",
		map[string]any{"registration_proof": "callers-proof"}),
	"PUT /api/internal/session-moves/{session_id} (assigned)": callerSessionMoveStep("assignment",
		map[string]any{"person": "alice", "generation": "2026-12-21T14:25:00Z"}),
	"PUT /api/internal/session-moves/{session_id} (consumed)": callerSessionMoveStep("consumption",
		map[string]any{"person": "alice"}),
})

func callerSessionMoveStep(step string, body map[string]any) CallerWrite {
	return func(*testing.T, *testserver.RouteTour) CallerSend {
		sent := map[string]any{"sandbox_uid": callerSessionMoveSandbox}
		maps.Copy(sent, body)
		return CallerSend{Target: "/api/v2/session-moves/" + apitest.TourSession + "/" + step, Body: sent}
	}
}
