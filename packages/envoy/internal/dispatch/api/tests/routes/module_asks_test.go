//go:build testhooks

package routes_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(postCalls, "postCalls", map[string]postCall{
	"POST /api/v1/asks/{id}/rewrites":            noObject,
	"POST /api/v1/asks/{id}/instructed-rewrites": noObject,
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/issues/{key}/asks":                {postCall: v1PostCall("POST /api/v1/issues/{key}/asks")},
	"POST /api/v2/artifacts/{id}/asks":              {postCall: v1PostCall("POST /api/v1/artifacts/{id}/asks")},
	"POST /api/v2/artifacts/{id}/approval-requests": {postCall: v1PostCall("POST /api/v1/artifacts/{id}/approval-requests")},
	"POST /api/v2/asks/{id}/instructed-rewrites":    {postCall: noObject},
	"POST /api/v2/asks/{id}/rewrites":               {postCall: noObject},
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
	"POST /api/v2/asks/{id}/rewrites": {
		{Name: "an ask id that is no UUID", Change: refusalPath("id", "not-a-uuid"), Code: apicode.AskIDInput},
	},
	"POST /api/v2/asks/{id}/instructed-rewrites": {
		{Name: "an ask id that is no UUID", Change: refusalPath("id", "not-a-uuid"), Code: apicode.AskIDInput},
	},
	"GET /api/v2/asks/{id}/rewrites/stream": {
		{Name: "an ask id that is no UUID", Change: refusalPath("id", "not-a-uuid"), Code: apicode.AskIDInput},
	},
	"GET /api/v2/issues/{key}/ask-threads": {
		{Name: "a before that is no time and id", Change: refusalQueryReplaced("before", "yesterday"), Code: apicode.PositionInvalid},
		{Name: "an after above the newest thread", Change: refusalQueryReplaced("after", "2999-01-01T00:00:00.000000Z,"+uuid.NewString()), Code: apicode.PositionInvalid},
		{Name: "an empty author", Change: refusalQueryReplaced("author", ""), Code: apicode.InvalidQuery},
	},
})

var _ = callerWriteRows.Add("callerWriteRows",
	callerHook("POST /api/v1/issues/{key}/_test/ask-repair", func(t *testing.T, tour *testserver.RouteTour, pattern string) callerSend {
		return callerSend{target: strings.ReplaceAll(pattern, "{key}", tour.Issue(t).Key), body: map[string]any{"ask_id": callerAsk(t, tour)}}
	}),
)
