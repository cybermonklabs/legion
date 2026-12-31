//go:build testhooks

package routes_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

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
	"GET /api/v2/agents": {
		{Name: "an after outside the order of session_id", Change: refusalQuery("after", "ses_tour"), Code: apicode.InvalidQuery},
	},
})

var _ = routeProbeQueriesByModule.Add("routeProbeQueriesByModule", map[string]func(owned crossProject) map[string]string{
	"agents": func(owned crossProject) map[string]string {
		return map[string]string{
			"GET /api/v1/agents/states":                      url.Values{"id": {apitest.SessionActor()["id"].(string)}}.Encode(),
			"GET /api/v1/agents/pods":                        url.Values{"id": {apitest.SessionActor()["id"].(string)}}.Encode(),
			"GET /api/v2/known-sessions":                     url.Values{"id": {apitest.SessionActor()["id"].(string)}}.Encode(),
			"GET /api/v2/agents/states":                      url.Values{"id": {apitest.SessionActor()["id"].(string)}}.Encode(),
			"GET /api/v2/agents/pods":                        url.Values{"id": {apitest.SessionActor()["id"].(string)}}.Encode(),
			"GET /api/v1/agents/{session_id}/stream/history": url.Values{"before": {"probe"}}.Encode(),
			"GET /api/v2/agents/{session_id}/stream/history": url.Values{"before": {"probe"}}.Encode(),
		}
	},
})

var _ = callerWriteRows.Add("callerWriteRows",
	callerHook("POST /api/v1/agents/{session_id}/stream/_test/publish", func(_ *testing.T, _ *testserver.RouteTour, pattern string) callerSend {
		return callerSend{target: strings.ReplaceAll(pattern, "{session_id}", "11111111-2222-3333-4444-555555555555"),
			raw: []byte(`{"v":1,"kind":"test"}`), contentType: "application/json"}
	}),
)
