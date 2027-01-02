//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/locksteps"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

var _ = apitest.AppendRows(&callerWholeMounts, "callerWholeMounts", apitest.Itself, []string{
	// The project's daemon sees the item only after the item's session has proven the project with its
	// own token.
	"PUT /api/v2/messages/{id}/deliveries/{attempt}/state",
	"POST /api/v2/messages/{id}/replies",
	"PUT /api/v2/comments/{id}/deliveries/{attempt}/state",
	"POST /api/v2/comments/{id}/direct-replies",
})

var _ = apitest.AddRows(routesWithTheirOwnValidator, "routesWithTheirOwnValidator", map[string]bool{
	"GET /api/v2/artifacts/{id}/comments":      true,
	"GET /api/v2/comments/{id}/body":           true,
	"GET /api/v2/issues/{key}/comments":        true,
	"GET /api/v2/issues/{key}/comment-threads": true,
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/issues/{key}/comments":        {postCall: v1PostCall("POST /api/v1/issues/{key}/comments")},
	"POST /api/v2/artifacts/{id}/comments":      {postCall: v1PostCall("POST /api/v1/artifacts/{id}/comments")},
	"POST /api/v2/issues/{key}/messages":        {postCall: v1PostCall("POST /api/v1/issues/{key}/messages")},
	"POST /api/v2/agents/{session_id}/messages": {postCall: v1PostCall("POST /api/v1/agents/{session_id}/messages")},
	"POST /api/v2/broadcasts":                   {postCall: postCall{succeeds: true, body: map[string]any{"body": "To everyone.", "delivery": "btw", "session_ids": []string{"s1"}}}},
	"POST /api/v2/comments/{id}/replies":        {postCall: v1PostCall("POST /api/v1/comments/{id}/reply")},
	"POST /api/v2/messages/{id}/replies":        {postCall: v1PostCall("POST /api/v1/messages/{id}/reply")},
	"POST /api/v2/agents/{session_id}/comments": {postCall: postCall{succeeds: true, body: map[string]any{"body": "A direct post.", "delivery": "btw"}}},
	"POST /api/v2/comments/{id}/direct-replies": {
		postCall: postCall{succeeds: true, session: true, body: map[string]any{
			"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "Answered directly."}},
		id: func(f everyKindFixture) string { return f.message },
	},
	"POST /api/v2/issues/{key}/notice-comments": {
		postCall: postCall{succeeds: true, body: map[string]any{
			"body":  "A notice whose node names its project.\n\n<!-- legion-outbox:7 -->",
			"actor": map[string]string{"kind": "session", "id": "legion-daemon:LOCK"},
		}},
		daemon: true,
	},
	"PUT /api/v2/comments/{id}/decision": {
		postCall:     postCall{succeeds: true, askBlock: decidedAskBlock},
		sendPrepared: decideWithAnAsk,
	},
	"PUT /api/v2/comments/{id}/state": {
		postCall: postCall{succeeds: true, askBlock: acceptedAskBlock, body: map[string]any{"state": "accepted"}},
		id:       func(f everyKindFixture) string { return f.suggestion },
	},
	"POST /api/v2/comments/{id}/deliveries": {postCall: noObject},
	"POST /api/v2/messages/{id}/deliveries": {postCall: noObject},
})

const decidedAskBlock = "every-create-decided"

func decideWithAnAsk(t *testing.T, rig *locksteps.StoreWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder {
	t.Helper()
	document := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+fixture.issue, "decided.md", "# Decided\n\nWhat the decision replaces.\n").Artifact.ID
	suggestion := apitest.CreateThreadComment(t, rig.Handler, fixture.issue, map[string]any{
		"body": "Ask it instead.", "anchor": map[string]any{"artifact": document, "quote": "What the decision replaces."},
		"suggestion": map[string]string{"replace_with": apitest.AskBlockMarkdown(decidedAskBlock, "Does a decided ask name its project?")},
	}, "alice")
	return apitest.DispatchRequest(t, rig.Handler, method, strings.Replace(pattern, "{id}", suggestion.ID, 1), map[string]any{
		"decision": "accepted", "precondition": map[string]any{"document": apitest.ReadDocumentPrecondition(t, rig.Handler, document).Token},
	}, "alice")
}

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"POST /api/v2/artifacts/{id}/comments": {
		{Name: "a quote the document does not hold", Change: refusalDocumentAnchor("quote", "words the tour never wrote"), Code: apicode.TargetNotFound},
		{Name: "a quote the document holds in several places", Change: refusalDocumentAnchor("quote", "a"), Code: apicode.TargetAmbiguous},
		{Name: "a mark_id the document does not hold", Change: refusalDocumentAnchor("mark_id", "mark-the-tour-never-made"), Code: apicode.AnchorMissing},
		{Name: "a quote in a retired document", Change: refusalQuoteInRetiredProjectDocument, Code: apicode.DocumentRetired},
	},
	"POST /api/v2/issues/{key}/comments": {
		{Name: "a quote the spec does not hold", Change: refusalBody("anchor", map[string]any{"artifact": "spec", "quote": "words the tour never wrote"}), Code: apicode.TargetNotFound},
		{Name: "a quote the spec holds in several places", Change: refusalBody("anchor", map[string]any{"artifact": "spec", "quote": "a"}), Code: apicode.TargetAmbiguous},
		{Name: "an anchor naming no document of the issue", Change: refusalBody("anchor", map[string]any{"artifact": "no-such-document", "quote": "a"}), Code: apicode.NotFound},
	},
	"PATCH /api/v2/comments/{id}": {
		{Name: "an edit made over words a later edit replaced", Change: refusalBody("words_revision", "0"), Code: apicode.NodeChanged},
	},
	"PUT /api/v2/comments/{id}/body": {
		{Name: "no If-Match", Change: refusalWithoutHeader("If-Match"), Code: apicode.PreconditionRequired},
		{Name: "If-Match: *", Change: refusalHeader("If-Match", "*"), Code: apicode.PreconditionRequired},
		{Name: "an If-Match naming a body another save replaced", Change: refusalCommentSavedSince, Code: apicode.PreconditionFailed},
		{Name: "another person's comment", Change: refusalAsBob, Code: apicode.NotAuthor},
	},
	"GET /api/v2/issues/{key}/comment-threads": {
		{Name: "a before that is no time and id", Change: refusalQueryReplaced("before", "yesterday"), Code: apicode.PositionInvalid},
		{Name: "an after above the newest thread", Change: refusalQueryReplaced("after", "2999-01-01T00:00:00.000000Z,"+uuid.NewString()), Code: apicode.PositionInvalid},
		{Name: "an empty author", Change: refusalQueryReplaced("author", ""), Code: apicode.InvalidQuery},
	},
	"GET /api/v2/messages/{id}": {
		{Name: "a direct thread read while the listener reads its successors", Change: refusalSuccessorsPending, Code: apicode.EnvoyUnavailable},
	},
	"GET /api/v2/messages/{id}/corrections": {
		{Name: "a direct thread read while the listener reads its successors", Change: refusalSuccessorsPending, Code: apicode.EnvoyUnavailable},
	},
	"GET /api/v2/issues/{key}/message-threads": {
		{Name: "a before that is no time and id", Change: refusalQueryReplaced("before", "yesterday"), Code: apicode.PositionInvalid},
		{Name: "an after above the newest thread", Change: refusalQueryReplaced("after", "2999-01-01T00:00:00.000000Z,"+uuid.NewString()), Code: apicode.PositionInvalid},
		{Name: "an empty author", Change: refusalQueryReplaced("author", ""), Code: apicode.InvalidQuery},
	},
	"PUT /api/v2/comments/{id}/decision": {
		{Name: "an accept that names nothing that was read", Change: refusalBody("decision", "accepted"), Code: apicode.PreconditionRequired},
		{Name: "a decision that is neither of the two", Change: refusalBody("decision", "postponed"), Code: apicode.InvalidInput},
	},
	"PUT /api/v2/comments/{id}/state": {
		{Name: "an accept of a suggestion on a plan document its plan task holds, by a caller that is not its holder", Change: refusalWriteToHeldPlan(heldPlanSuggestionAccept), Code: apicode.RunReportForbidden},
	},
	"DELETE /api/v2/comments/{id}": {
		{Name: "a delete of an insertion suggested on a plan document its plan task holds, by a caller that is not its holder", Change: refusalWriteToHeldPlan(heldPlanInsertionDelete), Code: apicode.RunReportForbidden},
	},
})

func refusalWithoutHeader(name string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		request.Header = request.Header.Clone()
		request.Header.Del(name)
		return request
	}
}

func refusalSuccessorsPending(t *testing.T, tour *testserver.RouteTour, _ testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	testcleanup.Add(t, tour.Listener.HoldSuccessors(apitest.TourRecipient))
	return testserver.TourRequest{
		Path:  map[string]string{"id": tour.DirectMessage(t)},
		Query: url.Values{"session": {"session-tour-successor"}},
		As:    testserver.TourBearer("agent-token"),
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

func heldPlanSuggestionAccept(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue, plan model.Artifact) (map[string]string, any) {
	t.Helper()
	suggestion := apitest.CreateThreadComment(t, tour.Handler, issue.Key, map[string]any{
		"body": "Say the step plainer.", "anchor": map[string]any{"artifact": plan.Slug, "quote": "The step the tour plans."},
		"suggestion": map[string]any{"replace_with": "The plainer step the tour plans."},
	}, "alice")
	testserver.AwaitSettled(t, tour.Database, plan.ID)
	return map[string]string{"id": suggestion.ID}, map[string]any{"state": "accepted"}
}

func heldPlanInsertionDelete(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue, plan model.Artifact) (map[string]string, any) {
	t.Helper()
	const mark, inserted = "tour-held-plan-insertion", "A step the tour suggests."
	testserver.AwaitSettled(t, tour.Database, plan.ID)
	apitest.WriteCraftedMark(t, tour.Database, testserver.RoutedDocuments(t, tour.Served), plan.ID, apitest.BrowserSuggestion(mark, "user:alice", "insert"), inserted)
	testserver.AwaitSettled(t, tour.Database, plan.ID)
	storeInOneUpdate(t, tour.Database, plan.ID)
	tour.Set(t, sidebyside.State{Evicted: plan.ID})
	suggestion := apitest.CreateThreadComment(t, tour.Handler, issue.Key, map[string]any{
		"body": "Add this step.", "anchor": map[string]string{"artifact": plan.Slug, "mark_id": mark},
		"suggestion": map[string]string{"replace_with": inserted},
	}, "alice")
	testserver.AwaitSettled(t, tour.Database, plan.ID)
	return map[string]string{"id": suggestion.ID}, nil
}

func refusalQuoteInRetiredProjectDocument(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	apitest.RetireTestDocument(t, tour.Database, request.Path["id"])
	return refusalDocumentAnchor("quote", "passage")(t, tour, request)
}
