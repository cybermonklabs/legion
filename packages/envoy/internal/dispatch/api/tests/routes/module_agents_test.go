//go:build testhooks

package routes_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = apitest.AppendRows(&callerWholeMounts, "callerWholeMounts", apitest.Itself, []string{
	// A credential that holds no scope, and a session's own token, are held to what the request names.
	"GET /api/v2/agents/{session_id}/answers",
})

var _ = apitest.AddRows(postCalls, "postCalls", map[string]postCall{
	"POST /api/v1/agents/{session_id}/interrupts": noObject,
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/agents/{session_id}/interrupts": {postCall: noObject},
	"POST /api/v2/agents/{session_id}/rewinds":    {postCall: noObject},
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"GET /api/v2/agents/{session_id}/answers": {
		{Name: "a session_id that is no session id", Change: refusalPath("session_id", "no session"), Code: apicode.InvalidSessionID},
		{Name: "a to that is not after its from", Change: refusalReversedWindow, Code: apicode.InvalidQuery},
	},
	"GET /api/v2/agents/{session_id}/stream/history": {
		{Name: "a session_id that is not a UUID", Change: refusalPath("session_id", "no session"), Code: apicode.SessionIDInput},
		{Name: "an empty cursor", Change: refusalQueryReplaced("before", ""), Code: apicode.InvalidQuery},
		{Name: "a cursor the session did not answer", Change: refusalQueryReplaced("before", "unanswered"), Code: apicode.AgentHistoryNoAnswer},
	},
	"GET /api/v2/known-sessions": {
		{Name: "an id that is no session id", Change: refusalQuery("id", "no session"), Code: apicode.InvalidQuery},
	},
	"POST /api/v2/agents/{session_id}/interrupts": {
		{Name: "an id that is no uuid", Change: refusalPath("session_id", "not-a-uuid"), Code: apicode.SessionIDInput},
		{Name: "an empty turn id", Change: refusalBody("turn_id", ""), Code: apicode.InterruptInput},
		{Name: "no session answers", Change: refusalPath("session_id", "cccccccc-cccc-4ccc-accc-cccccccccccc"), Code: apicode.AgentNoAnswer},
		{Name: "a person-scoped broker token naming another session", Change: refusalAnotherSession, Code: apicode.ActorSessionMismatch},
	},
	"POST /api/v2/agents/{session_id}/rewinds": {
		{Name: "an id that is no uuid", Change: refusalPath("session_id", "not-a-uuid"), Code: apicode.InvalidInput},
		{Name: "an empty cursor", Change: refusalBody("cursor", ""), Code: apicode.InvalidInput},
		{Name: "a cursor longer than its bound", Change: refusalBody("cursor", strings.Repeat("c", contracts.AgentStreamHistoryCursorBytes+1)), Code: apicode.CapExceeded},
		{Name: "a seq that no view has", Change: refusalBody("seq", 0), Code: apicode.InvalidInput},
		{Name: "a member that the route does not take", Change: refusalBody("turn_id", "turn-1"), Code: apicode.InvalidInput},
		{Name: "no session answers", Change: refusalPath("session_id", "cccccccc-cccc-4ccc-accc-cccccccccccc"), Code: apicode.AgentNoAnswer},
		{Name: "a person-scoped broker token naming another session", Change: refusalAnotherSession, Code: apicode.ActorSessionMismatch},
	},
	"PATCH /api/v2/agents/{session_id}": {
		{Name: "an id that is no uuid", Change: fromAgentSetting(refusalPath("session_id", "not-a-uuid")), Code: apicode.InvalidInput},
		{Name: "both model and thinking", Change: fromAgentSetting(refusalBody("thinking", "high")), Code: apicode.InvalidInput},
		{Name: "an empty model", Change: fromAgentSetting(refusalBody("model", "")), Code: apicode.InvalidInput},
		{Name: "a member that is no setting", Change: fromAgentSetting(refusalBody("effort", "high")), Code: apicode.InvalidInput},
		{Name: "no session answers", Change: fromAgentSetting(refusalPath("session_id", "cccccccc-cccc-4ccc-accc-cccccccccccc")), Code: apicode.AgentNoAnswer},
		{Name: "a person-scoped broker token naming another session", Change: fromAgentSetting(refusalAnotherSession), Code: apicode.ActorSessionMismatch},
	},
	"GET /api/v2/agents": {
		{Name: "an after outside the order of session_id", Change: refusalAfterInTheOrderOfHeartbeats, Code: apicode.InvalidInput},
		{Name: "the pods of no named session", Change: refusalQuery("include", "pod"), Code: apicode.InvalidInput},
		{Name: "an empty id", Change: refusalQuery("ids", ""), Code: apicode.InvalidInput},
		{Name: "a role longer than its bound", Change: refusalQuery("role", strings.Repeat("r", core.KnownSessionIDMax+1)), Code: apicode.CapExceeded},
	},
})

// fromAgentSetting changes the request of the tour's step "a person's change of the model", not the
// route's first step, which is the session's own report of its held messages.
func fromAgentSetting(change func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, _ testserver.TourRequest) testserver.TourRequest {
		t.Helper()
		for _, step := range testserver.TourSteps() {
			if step.Name == testserver.AgentSettingStep {
				return change(t, tour, step.Setup(t, tour))
			}
		}
		t.Fatalf("the tour has no step %q", testserver.AgentSettingStep)
		return testserver.TourRequest{}
	}
}
