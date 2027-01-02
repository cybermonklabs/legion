//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/locksteps"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = apitest.AppendRows(&callerWholeMounts, "callerWholeMounts", apitest.Itself, []string{
	// A person who is no administrator approves.
	"PUT /api/v2/issues/{key}/decisions/{block_id}/state",
})

var _ = apitest.AddRows(routesWithTheirOwnValidator, "routesWithTheirOwnValidator", map[string]bool{
	"GET /api/v2/issues/{key}/references": true,
	"GET /api/v2/reference-targets":       true,
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"GET /api/v2/nodes": {
		{Name: "a project that is no project key", Change: refusalQuery("project", "lower"), Code: apicode.InvalidProject},
	},
	"GET /api/v2/reference-targets": {
		{Name: "a ref that is no reference", Change: refusalQuery("ref", "not a ref"), Code: apicode.InvalidReference},
	},
	"GET /api/v2/reference-rows": {
		{Name: "a to that is no reference", Change: refusalQueryReplaced("to", "not a ref"), Code: apicode.InvalidReference},
		{Name: "a to that names a document, not an issue", Change: refusalQueryReplaced("to", "dispatch://NOPE-1/spec"), Code: apicode.InvalidReference},
		{Name: "a to that names no issue", Change: refusalQueryReplaced("to", "dispatch://NOPE-404"), Code: apicode.NotFound},
		{Name: "a surface no page draws", Change: refusalQueryReplaced("surface", "margin"), Code: apicode.InvalidQuery},
		{Name: "no node kind", Change: refusalQueryReplaced("node_kind", ""), Code: apicode.InvalidQuery},
		{Name: "a person-scoped broker token naming another session", Change: refusalAnotherSession, Code: apicode.ActorSessionMismatch},
	},
	"GET /api/v2/reference-row-count": {
		{Name: "a to that names a document, not an issue", Change: refusalQueryReplaced("to", "dispatch://NOPE-1/spec"), Code: apicode.InvalidReference},
		{Name: "a to that names no issue", Change: refusalQueryReplaced("to", "dispatch://NOPE-404"), Code: apicode.NotFound},
		{Name: "no edge kind", Change: refusalQueryReplaced("kind", ""), Code: apicode.InvalidQuery},
		{Name: "a person-scoped broker token naming another session", Change: refusalAnotherSession, Code: apicode.ActorSessionMismatch},
	},
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/issues/{key}/node-operations": {
		postCall: postCall{succeeds: true},
		sendPrepared: func(t *testing.T, rig *locksteps.StoreWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder {
			t.Helper()
			source := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+fixture.issue+"/messages",
				map[string]any{"body": "Every write keeps its order."}, "alice")
			apitest.RequireTaken(t, "write the requirement's source", source, http.StatusCreated)
			return apitest.DispatchRequest(t, rig.Handler, method, strings.Replace(pattern, "{key}", fixture.issue, 1), map[string]any{
				"ops": []map[string]any{{
					"op": "create", "kind": "requirement", "text": "Writes keep their order.",
					"under": "dispatch://" + fixture.issue + "/message/" + apitest.DecodeBody[model.Message](t, source).ID,
				}},
			}, "alice")
		},
	},
	"POST /api/v2/nodes":                            {postCall: noObject},
	"POST /api/v2/issues/{key}/lenses":              {postCall: noObject},
	"POST /api/v2/issues/{key}/constraints":         {postCall: noObject},
	"POST /api/v2/issues/{key}/nodes/{id}/findings": {postCall: noObject},
	"POST /api/v2/issues/{key}/nodes/{id}/pointers": {postCall: noObject},
	"POST /api/v2/issues/{key}/risks":               {postCall: noObject},
})
