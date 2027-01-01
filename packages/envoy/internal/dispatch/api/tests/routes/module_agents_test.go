//go:build testhooks

package routes_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = apitest.AppendRows(&callerWholeMounts, "callerWholeMounts", apitest.Itself, []string{
	// A credential that holds no scope, and a session's own token, are held to what the request names.
	"GET /api/v2/agents/{session_id}/answers",
	"PATCH /api/v2/agents/{session_id}",
})

var _ = apitest.AddRows(postCalls, "postCalls", map[string]postCall{
	"POST /api/v1/agents/{session_id}/interrupts": noObject,
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/agents/{session_id}/interrupts": {postCall: noObject},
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
	"PATCH /api/v2/agents/{session_id}": {
		{Name: "an id that is no uuid", Change: refusalPath("session_id", "not-a-uuid"), Code: apicode.SessionIDInput},
		{Name: "both model and thinking", Change: refusalBody("thinking", "high"), Code: apicode.InvalidBody},
		{Name: "an empty model", Change: refusalBody("model", ""), Code: apicode.InvalidBody},
		{Name: "a member that is no setting", Change: refusalBody("effort", "high"), Code: apicode.InvalidBody},
		{Name: "no session answers", Change: refusalPath("session_id", "cccccccc-cccc-4ccc-accc-cccccccccccc"), Code: apicode.AgentNoAnswer},
		{Name: "a person-scoped broker token naming another session", Change: refusalAnotherSession, Code: apicode.ActorSessionMismatch},
	},
	"GET /api/v2/agents": {
		{Name: "an after outside the order of session_id", Change: refusalAfterInTheOrderOfHeartbeats, Code: apicode.InvalidInput},
		{Name: "the pods of no named session", Change: refusalQuery("include", "pod"), Code: apicode.InvalidInput},
		{Name: "an empty id", Change: refusalQuery("ids", ""), Code: apicode.InvalidInput},
		{Name: "a role longer than its bound", Change: refusalQuery("role", strings.Repeat("r", core.KnownSessionIDMax+1)), Code: apicode.CapExceeded},
	},
})

var _ = callerWriteRows.Add("callerWriteRows",
	callerHook("POST /api/v1/agents/{session_id}/stream/_test/publish", func(_ *testing.T, _ *testserver.RouteTour, pattern string) callerSend {
		return callerSend{target: strings.ReplaceAll(pattern, "{session_id}", "11111111-2222-3333-4444-555555555555"),
			raw: []byte(`{"v":1,"kind":"test"}`), contentType: "application/json"}
	}),
)
