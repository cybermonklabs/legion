//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(scopedReadForms, "scopedReadForms", map[string][]string{
	"GET /api/v2/issues/{key}/comments": {"", "one document"},
	"GET /api/v2/comments/{id}": {"a thread on the spec", "a thread on the reserved document", "with its blocks",
		"a reply with its blocks", "a reply to an ask with its blocks", "a short id"},
	"GET /api/v2/artifacts/{id}/comments":      {"", "a short id"},
	"GET /api/v2/issues/{key}/messages":        {"", "an issue whose spec is reserved"},
	"GET /api/v2/messages/{id}":                {"a thread on the spec", "a thread on a reserved spec", "with its blocks", "a reply with its blocks", "a short id"},
	"GET /api/v2/agents/{session_id}/messages": {""},
	"GET /api/v2/broadcasts/{id}":              {""},
})

var _ = apitest.AddRows(scopedReadExclusions, "scopedReadExclusions", map[string]string{
	"GET /api/v2/comments/{id}/corrections": "the /api/v2 sibling of GET /api/v1/comments/{id}/history, which no page reads",
	"GET /api/v2/messages/{id}/corrections": "the /api/v2 sibling of GET /api/v1/messages/{id}/history, which no page reads",
})

var _ = apitest.AddRows(scopedReadInventoryByModule, "scopedReadInventoryByModule", map[string]func() []scopedRead{
	"posts": func() []scopedRead {
		comment := []string{"comment"}
		message := []string{"message"}
		askAndComment := []string{"ask", "comment"}
		document := []string{scopedReadDocument}
		return []scopedRead{
			{route: "/api/v2/issues/{key}/comments", kinds: comment, target: scopedIssueV2("/comments?limit=200"),
				texts: scopedItemsOfComments, expect: scopedCommentsOnTheIssue(), kept: true},
			{route: "/api/v2/issues/{key}/comments", form: "one document", kinds: comment,
				target: func(f *scopedReadFixture) string {
					return "/api/v2/issues/" + f.issue + "/comments?artifact=" + f.notes
				},
				texts: scopedItemsOfComments, expect: scopedNames("cD2"), kept: true},
			{route: "/api/v2/comments/{id}", form: "a thread on the spec", kinds: comment,
				target: scopedItem("/api/v2/comments/", "cS", ""), texts: scopedCommentThreadV2, expect: scopedNames("cS", "cSr")},
			{route: "/api/v2/comments/{id}", form: "a thread on the reserved document", kinds: comment,
				target: scopedItem("/api/v2/comments/", "cD3", ""), texts: scopedCommentThreadV2, expect: scopedNames("cD3", "cD3r")},
			{route: "/api/v2/comments/{id}", form: "with its blocks", kinds: comment,
				target: scopedItem("/api/v2/comments/", "cD2", "?include=blocks"), texts: scopedCommentThreadV2, expect: scopedNames("cD2", "cD2r")},
			{route: "/api/v2/comments/{id}", form: "a reply with its blocks", kinds: comment,
				target: scopedItem("/api/v2/comments/", "cD2r", "?include=blocks"), texts: scopedCommentThreadV2, expect: scopedNames("cD2r", "cD2")},
			{route: "/api/v2/comments/{id}", form: "a reply to an ask with its blocks", kinds: askAndComment,
				target: scopedItem("/api/v2/comments/", "aRvr", "?include=blocks"), texts: scopedCommentThreadV2, expect: scopedNames("aRvr", "aRv")},
			{route: "/api/v2/comments/{id}", form: "a short id", kinds: comment, status: http.StatusConflict,
				target: scopedFixed("/api/v2/comments/" + scopedReadCommentPrefix), texts: scopedCandidates, expect: scopedNames("pc1", "pc2")},
			{route: "/api/v2/artifacts/{id}/comments", kinds: comment, target: scopedProjectV2("/comments"),
				texts: scopedItemsOfComments, expect: scopedNames("cP", "cPr", "aPr"), kept: true},
			{route: "/api/v2/artifacts/{id}/comments", form: "a short id", kinds: document, status: http.StatusConflict,
				target: scopedFixed("/api/v2/artifacts/" + scopedReadDocumentPrefix + "/comments"), texts: scopedDocumentCandidates,
				expect: scopedSharedDocuments()},
			{route: "/api/v2/issues/{key}/messages", kinds: message, target: scopedIssueV2("/messages?limit=200"),
				texts: scopedMessageItems, expect: scopedNames("mS", "mSr")},
			{route: "/api/v2/issues/{key}/messages", form: "an issue whose spec is reserved", kinds: message,
				target: scopedReserved("/api/v2/issues/", "/messages"), texts: scopedMessageItems, expect: scopedNames("mR", "mRr")},
			{route: "/api/v2/messages/{id}", form: "a thread on the spec", kinds: message,
				target: scopedItem("/api/v2/messages/", "mS", ""), texts: scopedMessageThreadV2, expect: scopedNames("mS", "mSr")},
			{route: "/api/v2/messages/{id}", form: "a thread on a reserved spec", kinds: message,
				target: scopedItem("/api/v2/messages/", "mR", ""), texts: scopedMessageThreadV2, expect: scopedNames("mR", "mRr")},
			{route: "/api/v2/messages/{id}", form: "with its blocks", kinds: message,
				target: scopedItem("/api/v2/messages/", "mS", "?include=blocks"), texts: scopedMessageThreadV2, expect: scopedNames("mS", "mSr")},
			{route: "/api/v2/messages/{id}", form: "a reply with its blocks", kinds: message,
				target: scopedItem("/api/v2/messages/", "mSr", "?include=blocks"),
				texts:  []scopedTextAt{{path: "blocks.item"}, {path: "blocks.item.parent"}}, expect: scopedNames("mSr", "mS")},
			{route: "/api/v2/messages/{id}", form: "a short id", kinds: message, status: http.StatusConflict,
				target: scopedFixed("/api/v2/messages/" + scopedReadMessagePrefix), texts: scopedCandidates, expect: scopedNames("pm1", "pm2")},
			{route: "/api/v2/agents/{session_id}/messages", kinds: message,
				target: scopedFixed("/api/v2/agents/" + scopedReadSession + "/messages?limit=200"), texts: scopedMessageItems, expect: scopedAgentConversations()},
			{route: "/api/v2/broadcasts/{id}", kinds: message,
				target: func(f *scopedReadFixture) string { return "/api/v2/broadcasts/" + f.broadcast }, texts: scopedRecipients, expect: scopedBroadcastCopies()},
		}
	},
})

var _ = apitest.AddRows(contentWriteProbesByModule, "contentWriteProbesByModule", map[string]func(f *contentProbeFixture) []contentWriteProbe{
	"posts": func(f *contentProbeFixture) []contentWriteProbe {
		return []contentWriteProbe{
			{"POST /api/v2/artifacts/{id}/comments", f.projectNotes.ID, http.StatusCreated,
				f.request(http.MethodPost, "/api/v2/artifacts/"+f.projectNotes.ID+"/comments", map[string]any{"body": "The notes read well at v2."})},
			{"PUT /api/v2/comments/{id}/state", f.spec, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, f.handler, http.MethodPut, "/api/v2/comments/"+f.suggest(t, "Background", "Setting")+"/state", map[string]string{"state": "accepted"}, "alice")
			}},
			{"PATCH /api/v2/comments/{id}", f.threads.ID, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, f.handler, http.MethodPatch, "/api/v2/comments/"+f.remark(t), map[string]any{"body": "A remark, edited at v2."}, "alice")
			}},
			{"DELETE /api/v2/comments/{id}", f.threads.ID, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, f.handler, http.MethodDelete, "/api/v2/comments/"+f.remark(t), nil, "alice")
			}},
			{"PUT /api/v2/comments/{id}/body", f.threads.ID, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
				id := f.remark(t)
				_, etag := testserver.CommentBodyRead(t, f.handler, id)
				saved := apitest.NewDispatchRequest(t, http.MethodPut, "/api/v2/comments/"+id+"/body", map[string]any{"body": "A remark, saved over the body it read."}, "alice")
				saved.Header.Set("If-Match", etag)
				answered := httptest.NewRecorder()
				f.handler.ServeHTTP(answered, saved)
				return answered
			}},
			{"POST /api/v2/comments/{id}/deliveries", f.threads.ID, http.StatusCreated, func(t *testing.T) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v2/comments/"+f.mentioned(t)+"/deliveries", map[string]any{"delivery": "btw"}, "alice")
			}},
			{"POST /api/v2/comments/{id}/replies", f.threads.ID, http.StatusCreated, func(t *testing.T) *httptest.ResponseRecorder {
				return apitest.BearerRequest(t, f.handler, http.MethodPost, "/api/v2/comments/"+f.mentioned(t)+"/replies", f.reply)
			}},
		}
	},
})
