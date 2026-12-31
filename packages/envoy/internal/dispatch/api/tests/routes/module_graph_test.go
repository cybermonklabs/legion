//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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

var _ = routeProbeQueriesByModule.Add("routeProbeQueriesByModule", map[string]func(owned crossProject) map[string]string{
	"graph": func(owned crossProject) map[string]string {
		referenceReads := []string{
			"/api/v1/issues/" + owned.issue + "/summary",
			"/api/v1/asks/" + owned.ask,
			"/api/v1/comments/" + owned.comment,
			"/api/v1/references/questions?" + url.Values{"kind": {"comment"}, "id": {owned.comment}}.Encode(),
		}
		referenceReadsV2 := append(slices.Clone(referenceReads),
			"/api/v2/issues/"+owned.issue,
			"/api/v2/asks/"+owned.ask,
			"/api/v2/comments/"+owned.comment,
			"/api/v2/asks?"+url.Values{"source": {"comment:" + owned.comment}}.Encode(),
		)
		referencedBy := url.Values{
			"to": {"dispatch://" + owned.issue}, "surface": {"header"},
			"kind": {"mentions,child_of,blocked_by,attached_to"}, "node_kind": {"artifact,block,comment,issue"},
		}.Encode()
		return map[string]string{
			"GET /api/v1/reference-reads":     url.Values{"read": referenceReads}.Encode(),
			"GET /api/v2/references":          url.Values{"to": {"dispatch://" + owned.issue}}.Encode(),
			"GET /api/v2/reference-reads":     url.Values{"read": referenceReadsV2}.Encode(),
			"GET /api/v2/reference-targets":   url.Values{"ref": {"dispatch://" + owned.issue}}.Encode(),
			"GET /api/v2/reference-rows":      referencedBy,
			"GET /api/v2/reference-row-count": referencedBy,
			"GET /api/v2/block-links":         url.Values{"from": {routeProbeSpec(owned)}, "to": {routeProbeSpec(owned)}}.Encode(),
			"GET /api/v2/lenses":              url.Values{"on": {routeProbeSpec(owned)}}.Encode(),
			"GET /api/v2/nodes":               url.Values{"person": {"alice"}}.Encode(),
		}
	},
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/issues/{key}/node-operations": {
		postCall: postCall{succeeds: true},
		sendPrepared: func(t *testing.T, rig *testserver.StoreWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder {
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
	"POST /api/v2/issues/{key}/lenses":              {postCall: noObject},
	"POST /api/v2/issues/{key}/constraints":         {postCall: noObject},
	"POST /api/v2/issues/{key}/nodes/{id}/findings": {postCall: noObject},
	"POST /api/v2/issues/{key}/nodes/{id}/pointers": {postCall: noObject},
	"POST /api/v2/issues/{key}/risks":               {postCall: noObject},
})
