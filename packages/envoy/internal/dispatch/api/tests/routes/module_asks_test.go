//go:build testhooks

package routes_test

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/locksteps"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
)

var _ = apitest.AppendRows(&callerWholeMounts, "callerWholeMounts", apitest.Itself, []string{
	// The approve-only gate reads the kind of an ask that its token sees.
	"PUT /api/v2/asks/{id}/state",
})

var _ = apitest.AddRows(filteredSights, "filteredSights", map[string]string{
	"POST /api/v2/asks": "it opens a question on a place that they see, and answers for a hidden one as for one that is not there",
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/issues/{key}/asks":                {postCall: v1PostCall("POST /api/v1/issues/{key}/asks")},
	"POST /api/v2/artifacts/{id}/asks":              {postCall: v1PostCall("POST /api/v1/artifacts/{id}/asks")},
	"POST /api/v2/artifacts/{id}/approval-requests": {postCall: v1PostCall("POST /api/v1/artifacts/{id}/approval-requests")},
	"POST /api/v2/asks": {sendPrepared: func(t *testing.T, rig *locksteps.StoreWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, method, pattern, map[string]any{"issue": fixture.issue, "question": "Does the one address store its node?"}, "alice")
	}},
	"POST /api/v2/asks/{id}/instructed-rewrites": {postCall: noObject},
	"POST /api/v2/asks/{id}/rewrites":            {postCall: noObject},
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"POST /api/v2/artifacts/{id}/asks": {
		{Name: "a recipient who has not signed in", Change: refusalBody("asked_of", "unknown@example.com"), Code: apicode.AssigneeNotAllowed},
		{Name: "a quote the document does not hold", Change: refusalDocumentAnchor("quote", "words the tour never wrote"), Code: apicode.TargetNotFound},
		{Name: "a quote the document holds in several places", Change: refusalDocumentAnchor("quote", "a"), Code: apicode.TargetAmbiguous},
		{Name: "a mark_id the document does not hold", Change: refusalDocumentAnchor("mark_id", "mark-the-tour-never-made"), Code: apicode.AnchorMissing},
	},
	"POST /api/v2/issues/{key}/asks": {
		{Name: "a recipient who has not signed in", Change: refusalBody("asked_of", "unknown@example.com"), Code: apicode.AssigneeNotAllowed},
		{Name: "a quote the spec does not hold", Change: refusalBody("anchor", map[string]any{"artifact": "spec", "quote": "words the tour never wrote"}), Code: apicode.TargetNotFound},
		{Name: "a quote the spec holds in several places", Change: refusalBody("anchor", map[string]any{"artifact": "spec", "quote": "a"}), Code: apicode.TargetAmbiguous},
		{Name: "an anchor naming no document of the issue", Change: refusalBody("anchor", map[string]any{"artifact": "no-such-document", "quote": "a"}), Code: apicode.NotFound},
	},
	"POST /api/v2/asks": {
		{Name: "a recipient who has not signed in", Change: refusalBody("asked_of", "unknown@example.com"), Code: apicode.InvalidInput},
		{Name: "a quote the document does not hold", Change: refusalAskAnchor("quote", "words the tour never wrote"), Code: apicode.TargetNotFound},
		{Name: "a quote the document holds in several places", Change: refusalAskAnchor("quote", "a"), Code: apicode.TargetAmbiguous},
		{Name: "a mark_id the document does not hold", Change: refusalAskAnchor("mark_id", "mark-the-tour-never-made"), Code: apicode.AnchorMissing},
		{Name: "two places", Change: refusalBody("issue", "TOUR-1"), Code: apicode.InvalidInput},
	},
	"GET /api/v2/issues/{key}/ask-threads": {
		{Name: "a before that is no time and id", Change: refusalQueryReplaced("before", "yesterday"), Code: apicode.PositionInvalid},
		{Name: "an after above the newest thread", Change: refusalQueryReplaced("after", "2999-01-01T00:00:00.000000Z,"+uuid.NewString()), Code: apicode.PositionInvalid},
		{Name: "an empty author", Change: refusalQueryReplaced("author", ""), Code: apicode.InvalidQuery},
	},
	"PATCH /api/v2/asks/{id}": {
		{Name: "a reword made over words a later reword replaced", Change: refusalRewordOverOlderWords, Code: apicode.NodeChanged},
	},
	"POST /api/v2/asks/{id}/rewrites": {
		{Name: "an ask id that is no UUID", Change: refusalPath("id", "not-a-uuid"), Code: apicode.AskIDInput},
	},
	"POST /api/v2/asks/{id}/instructed-rewrites": {
		{Name: "an ask id that is no UUID", Change: refusalPath("id", "not-a-uuid"), Code: apicode.AskIDInput},
	},
	"PUT /api/v2/asks/{id}/rewrite": {
		{Name: "an ask id that is no UUID", Change: refusalPath("id", "not-a-uuid"), Code: apicode.AskNotFound},
		{Name: "instructions past their bound", Change: refusalBody("instructions", strings.Repeat("x", askroutes.MaxInstructions+1)), Code: apicode.CapExceeded},
	},
	"GET /api/v2/asks/{id}/rewrites/stream": {
		{Name: "an ask id that is no UUID", Change: refusalPath("id", "not-a-uuid"), Code: apicode.AskIDInput},
	},
})

func refusalAskAnchor(name, value string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		document := request.Body.(map[string]any)["artifact"]
		return refusalBody("anchor", map[string]any{"artifact": document, name: value})(t, tour, request)
	}
}

func refusalRewordOverOlderWords(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	request.Body = map[string]any{"question": "Which way did the tour go?", "words_revision": "0"}
	return request
}
