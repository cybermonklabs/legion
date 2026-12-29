//go:build testhooks

package routes_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(routesNoSeedAnswers, "routesNoSeedAnswers", map[string]string{
	"GET /api/v1/agents/states":                      "an Envoy listener (ENVOY_URL)",
	"GET /api/v1/agents/{session_id}/stream/history": "a live session that answers its cursor through the agent stream relay (NATS)",
	"GET /api/v2/agents":                             "an Envoy listener (ENVOY_URL)",
	"GET /api/v2/agents/states":                      "an Envoy listener (ENVOY_URL)",
	"GET /api/v2/agents/{session_id}/stream/history": "a live session that answers its cursor through the agent stream relay (NATS)",
})

var _ = apitest.AddRows(postCalls, "postCalls", map[string]postCall{
	"POST /api/v1/agents/{session_id}/stream/_test/publish": noObject,
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]v2CreateCall{
	"POST /api/v2/agents/{session_id}/interrupts": {postCall: noObject},
})

var _ = apitest.AddRows(routeProbeQueriesByModule, "routeProbeQueriesByModule", map[string]func(owned crossProject) map[string]string{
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

var _ = apitest.AddRows(callerWriteRows, "callerWriteRows",
	callerHook("POST /api/v1/agents/{session_id}/stream/_test/publish", func(_ *testing.T, _ *testserver.RouteTour, pattern string) callerSend {
		return callerSend{target: strings.ReplaceAll(pattern, "{session_id}", "11111111-2222-3333-4444-555555555555"),
			raw: []byte(`{"v":1,"kind":"test"}`), contentType: "application/json"}
	}),
)
