//go:build testhooks

package routes_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = apitest.AddRows(routesWithTheirOwnValidator, "routesWithTheirOwnValidator", map[string]bool{
	"GET /api/v2/artifacts/{id}/comments": true,
	"GET /api/v2/comments/{id}/body":      true,
	"GET /api/v2/issues/{key}/comments":   true,
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/issues/{key}/comments":        {postCall: v1PostCall("POST /api/v1/issues/{key}/comments")},
	"POST /api/v2/artifacts/{id}/comments":      {postCall: v1PostCall("POST /api/v1/artifacts/{id}/comments")},
	"POST /api/v2/issues/{key}/messages":        {postCall: v1PostCall("POST /api/v1/issues/{key}/messages")},
	"POST /api/v2/agents/{session_id}/messages": {postCall: v1PostCall("POST /api/v1/agents/{session_id}/messages")},
	"POST /api/v2/broadcasts":                   {postCall: v1PostCall("POST /api/v1/broadcasts")},
	"POST /api/v2/comments/{id}/replies":        {postCall: v1PostCall("POST /api/v1/comments/{id}/reply")},
	"POST /api/v2/messages/{id}/replies":        {postCall: v1PostCall("POST /api/v1/messages/{id}/reply")},
	"POST /api/v2/issues/{key}/notice-comments": {
		postCall: postCall{succeeds: true, body: map[string]any{
			"body":  "A notice whose node names its project.\n\n<!-- legion-outbox:7 -->",
			"actor": map[string]string{"kind": "session", "id": "legion-daemon:LOCK"},
		}},
		daemon: true,
	},
	"PUT /api/v2/comments/{id}/state": {
		postCall: postCall{succeeds: true, askBlock: acceptedAskBlock, body: map[string]any{"state": "accepted"}},
		id:       func(f everyKindFixture) string { return f.suggestion },
	},
	"POST /api/v2/comments/{id}/deliveries": {postCall: noObject},
	"POST /api/v2/messages/{id}/deliveries": {postCall: noObject},
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]tourRefusal{
	"POST /api/v2/artifacts/{id}/comments": {
		{Name: "a quote the document does not hold", Change: refusalDocumentAnchor("quote", "words the tour never wrote"), Code: apicode.TargetNotFound},
		{Name: "a quote the document holds in several places", Change: refusalDocumentAnchor("quote", "a"), Code: apicode.TargetAmbiguous},
		{Name: "a mark_id the document does not hold", Change: refusalDocumentAnchor("mark_id", "mark-the-tour-never-made"), Code: apicode.AnchorMissing},
	},
	"POST /api/v2/issues/{key}/comments": {
		{Name: "a quote the spec does not hold", Change: refusalBody("anchor", map[string]any{"artifact": "spec", "quote": "words the tour never wrote"}), Code: apicode.TargetNotFound},
		{Name: "a quote the spec holds in several places", Change: refusalBody("anchor", map[string]any{"artifact": "spec", "quote": "a"}), Code: apicode.TargetAmbiguous},
		{Name: "an anchor naming no document of the issue", Change: refusalBody("anchor", map[string]any{"artifact": "no-such-document", "quote": "a"}), Code: apicode.NotFound},
	},
	"PUT /api/v2/comments/{id}/body": {
		{Name: "no If-Match", Change: refusalWithoutHeader("If-Match"), Code: apicode.PreconditionRequired},
		{Name: "If-Match: *", Change: refusalHeader("If-Match", "*"), Code: apicode.PreconditionRequired},
		{Name: "an If-Match naming a body another save replaced", Change: refusalCommentSavedSince, Code: apicode.PreconditionFailed},
		{Name: "another person's comment", Change: refusalAsBob, Code: apicode.NotAuthor},
	},
})

var _ = callerWriteRows.Add("callerWriteRows", map[string]callerWrite{
	"POST /api/v2/issues/{key}/notice-comments": func(t *testing.T, tour *testserver.RouteTour) callerSend {
		made := tour.Issue(t)
		return callerSend{target: "/api/v2/issues/" + made.Key + "/notice-comments", body: map[string]any{
			"body": "A toured notice.\n\n<!-- legion-outbox:7 -->", "actor": model.Actor{Kind: "session", ID: core.LegionDaemonSessionOfForTest(made.Key)},
		}}
	},
})

func refusalWithoutHeader(name string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		request.Header = request.Header.Clone()
		request.Header.Del(name)
		return request
	}
}

func refusalCommentSavedSince(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	saved := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v1/comments/"+request.Path["id"],
		map[string]any{"body": "Another tab's save of the toured comment."}, "alice")
	if saved.Code != http.StatusOK {
		t.Fatalf("the other save: %d %s", saved.Code, saved.Body.String())
	}
	return request
}
