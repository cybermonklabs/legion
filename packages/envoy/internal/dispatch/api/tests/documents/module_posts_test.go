//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(deletedDocumentAnswers, "deletedDocumentAnswers", map[string]deletedDocumentAnswer{
	"GET /api/v2/artifacts/{id}/comments":      answerLive,
	"POST /api/v2/artifacts/{id}/comments":     answer410,
	"PUT /api/v2/comments/{id}/decision":       answer410,
	"PUT /api/v2/comments/{id}/state":          answer410,
	"DELETE /api/v2/comments/{id}":             answer410,
	"GET /api/v2/issues/{key}/comments":        answerLive,
	"GET /api/v2/issues/{key}/comment-threads": answerLive,
	"POST /api/v2/issues/{key}/comments":       answer410,
})

var _ = apitest.AddRows(deletedRoutes, "deletedRoutes", map[string]deletedRoute{
	"GET /api/v2/artifacts/{id}/comments":  byID("v2", "/comments", nil),
	"POST /api/v2/artifacts/{id}/comments": byID("v2", "/comments", fixed(walkComment)),
	"PUT /api/v2/comments/{id}/decision": sentAt(issueDocument, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/comments/" + s.suggestion + "/decision"
	}, fixed(map[string]any{"decision": "rejected"})),
	"PUT /api/v2/comments/{id}/state": sentAt(issueDocument, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/comments/" + s.suggestion + "/state"
	}, fixed(map[string]any{"state": "accepted"})),
	"DELETE /api/v2/comments/{id}": sentAt(issueDocument, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/comments/" + s.insertion
	}, nil),
	"GET /api/v2/issues/{key}/comments":        sentAt(issueDocument, issueTarget("v2", "/comments"), nil),
	"GET /api/v2/issues/{key}/comment-threads": sentAt(issueDocument, issueTarget("v2", "/comment-threads"), nil),
	"POST /api/v2/issues/{key}/comments":       sentAt(issueDocument, issueTarget("v2", "/comments"), anchored(map[string]any{"body": "A comment the walk anchors."})),
})

var _ = scopedReadInventoryByModule.Add("scopedReadInventoryByModule", map[string][]scopedRead{
	"posts": {
		{route: "/api/v2/issues/{key}/comments", kinds: []string{"comment"}, target: scopedIssueV2("/comments?limit=200"),
			texts: scopedItemsOfComments, expect: scopedCommentsOnTheIssue(), kept: true},
		{route: "/api/v2/issues/{key}/comments", form: "one document", kinds: []string{"comment"},
			target: func(f *scopedReadFixture) string {
				return "/api/v2/issues/" + f.issue + "/comments?artifact=" + f.notes
			},
			texts: scopedItemsOfComments, expect: scopedNames("cD2"), kept: true},
		{route: "/api/v2/issues/{key}/comment-threads", kinds: []string{"comment"}, target: scopedIssueV2("/comment-threads"),
			texts: scopedCommentThreadItems, expect: scopedCommentThreads(), kept: true},
		{route: "/api/v2/issues/{key}/comment-threads", form: "of people", kinds: []string{"comment"}, target: scopedIssueV2("/comment-threads?person=in"),
			texts: scopedCommentThreadItems, expect: scopedNames("cS", "cSr", "cD3", "cD3r"), kept: true},
		{route: "/api/v2/issues/{key}/comment-threads", form: "of one document", kinds: []string{"comment"},
			target: func(f *scopedReadFixture) string {
				return "/api/v2/issues/" + f.issue + "/comment-threads?artifact=" + f.notes
			},
			texts: scopedCommentThreadItems, expect: scopedNames("cD2", "cD2r"), kept: true},
		{route: "/api/v2/comments/{id}", form: "a thread on the spec", kinds: []string{"comment"},
			target: scopedItem("/api/v2/comments/", "cS", ""), texts: scopedCommentThreadV2, expect: scopedNames("cS", "cSr")},
		{route: "/api/v2/comments/{id}", form: "a thread on the reserved document", kinds: []string{"comment"},
			target: scopedItem("/api/v2/comments/", "cD3", ""), texts: scopedCommentThreadV2, expect: scopedNames("cD3", "cD3r")},
		{route: "/api/v2/comments/{id}", form: "with its blocks", kinds: []string{"comment"},
			target: scopedItem("/api/v2/comments/", "cD2", "?include=blocks"), texts: scopedCommentThreadV2, expect: scopedNames("cD2", "cD2r")},
		{route: "/api/v2/comments/{id}", form: "a reply with its blocks", kinds: []string{"comment"},
			target: scopedItem("/api/v2/comments/", "cD2r", "?include=blocks"), texts: scopedCommentThreadV2, expect: scopedNames("cD2r", "cD2")},
		{route: "/api/v2/comments/{id}", form: "a reply to an ask with its blocks", kinds: []string{"ask", "comment"},
			target: scopedItem("/api/v2/comments/", "aRvr", "?include=blocks"), texts: scopedCommentThreadV2, expect: scopedNames("aRvr", "aRv")},
		{route: "/api/v2/comments/{id}", form: "a short id", kinds: []string{"comment"}, status: http.StatusConflict,
			target: scopedFixed("/api/v2/comments/" + scopedReadCommentPrefix), texts: scopedCandidates, expect: scopedNames("pc1", "pc2")},
		{route: "/api/v2/artifacts/{id}/comments", kinds: []string{"comment"}, target: scopedProjectV2("/comments"),
			texts: scopedItemsOfComments, expect: scopedNames("cP", "cPr", "aPr"), kept: true},
		{route: "/api/v2/artifacts/{id}/comments", form: "a short id", kinds: []string{scopedReadDocument}, status: http.StatusConflict,
			target: scopedFixed("/api/v2/artifacts/" + scopedReadDocumentPrefix + "/comments"), texts: scopedDocumentCandidates,
			expect: scopedSharedDocuments()},
		{route: "/api/v2/issues/{key}/messages", kinds: []string{"message"}, target: scopedIssueV2("/messages?limit=200"),
			texts: scopedMessageItems, expect: scopedNames("mS", "mSr")},
		{route: "/api/v2/issues/{key}/messages", form: "an issue whose spec is reserved", kinds: []string{"message"},
			target: scopedReserved("/api/v2/issues/", "/messages"), texts: scopedMessageItems, expect: scopedNames("mR", "mRr")},
		{route: "/api/v2/issues/{key}/message-threads", kinds: []string{"message"}, target: scopedIssueV2("/message-threads"),
			texts: scopedMessageItems, expect: scopedNames("mS", "mSr")},
		{route: "/api/v2/issues/{key}/message-threads", form: "of people", kinds: []string{"message"}, target: scopedIssueV2("/message-threads?person=in"),
			texts: scopedMessageItems, expect: scopedNames("mS", "mSr")},
		{route: "/api/v2/issues/{key}/message-threads", form: "of agents", kinds: []string{"message"}, target: scopedIssueV2("/message-threads?person=none"),
			texts: scopedMessageItems, expect: scopedNames("mN", "mNr")},
		{route: "/api/v2/messages/{id}", form: "a thread on the spec", kinds: []string{"message"},
			target: scopedItem("/api/v2/messages/", "mS", ""), texts: scopedMessageThreadV2, expect: scopedNames("mS", "mSr")},
		{route: "/api/v2/messages/{id}", form: "a thread on a reserved spec", kinds: []string{"message"},
			target: scopedItem("/api/v2/messages/", "mR", ""), texts: scopedMessageThreadV2, expect: scopedNames("mR", "mRr")},
		{route: "/api/v2/messages/{id}", form: "with its blocks", kinds: []string{"message"},
			target: scopedItem("/api/v2/messages/", "mS", "?include=blocks"), texts: scopedMessageThreadV2, expect: scopedNames("mS", "mSr")},
		{route: "/api/v2/messages/{id}", form: "a reply with its blocks", kinds: []string{"comment"},
			target: scopedItem("/api/v2/messages/", "mSr", "?include=blocks"),
			texts:  []scopedTextAt{{path: "blocks.item"}, {path: "blocks.item.parent"}}, expect: scopedNames("mSr", "mS")},
		{route: "/api/v2/messages/{id}", form: "a short id", kinds: []string{"comment"}, status: http.StatusConflict,
			target: scopedFixed("/api/v2/messages/" + scopedReadMessagePrefix), texts: scopedCandidates, expect: scopedNames("pm1", "pm2")},
		{route: "/api/v2/agents/{session_id}/comments", kinds: []string{"comment"},
			target: scopedFixed("/api/v2/agents/" + scopedReadSession + "/comments?limit=200"), texts: scopedConversationItems, expect: scopedAgentConversations()},
		{route: "/api/v2/agents/{session_id}/messages", kinds: []string{"message"},
			target: scopedFixed("/api/v2/agents/" + scopedReadSession + "/messages?limit=200"), texts: scopedMessageItems, expect: scopedAgentConversations()},
		{route: "/api/v2/broadcasts/{id}", kinds: []string{"message"},
			target: func(f *scopedReadFixture) string { return "/api/v2/broadcasts/" + f.broadcast }, texts: scopedRecipients, expect: scopedBroadcastCopies()},
	},
})

var _ = contentWriteProbesByModule.Add("contentWriteProbesByModule", map[string]func(f *contentProbeFixture) []contentWriteProbe{
	"posts": func(f *contentProbeFixture) []contentWriteProbe {
		return []contentWriteProbe{
			{"POST /api/v2/artifacts/{id}/comments", f.projectNotes.ID, http.StatusCreated,
				f.request(http.MethodPost, "/api/v2/artifacts/"+f.projectNotes.ID+"/comments", map[string]any{"body": "The notes read well at v2."})},
			{"PUT /api/v2/comments/{id}/state", f.spec, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, f.handler, http.MethodPut, "/api/v2/comments/"+f.suggest(t, "Background", "Setting")+"/state", map[string]string{"state": "accepted"}, "alice")
			}},
			{"PUT /api/v2/comments/{id}/decision", f.spec, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, f.handler, http.MethodPut, "/api/v2/comments/"+f.suggest(t, "Background", "Backdrop")+"/decision", map[string]any{"decision": "rejected"}, "alice")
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
			{"POST /api/v2/comments/{id}/direct-replies", f.threads.ID, http.StatusCreated, func(t *testing.T) *httptest.ResponseRecorder {
				return apitest.BearerRequest(t, f.handler, http.MethodPost, "/api/v2/comments/"+f.directPost(t)+"/direct-replies", f.reply)
			}},
			{"PUT /api/v2/comments/{id}/deliveries/{attempt}/state", f.threads.ID, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
				return apitest.BearerRequest(t, f.handler, http.MethodPut, "/api/v2/comments/"+f.directPost(t)+"/deliveries/1/state",
					map[string]any{"actor": map[string]any{"kind": "session", "id": apitest.TourRecipient}, "state": "accepted"})
			}},
			{"PUT /api/v2/comments/{id}/followers/{session_id}", f.threads.ID, http.StatusOK,
				f.request(http.MethodPut, "/api/v2/comments/"+f.followedThread+"/followers/"+f.threadFollower, nil)},
			{"DELETE /api/v2/comments/{id}/followers/{session_id}", f.threads.ID, http.StatusNoContent,
				f.request(http.MethodDelete, "/api/v2/comments/"+f.followedThread+"/followers/"+f.threadFollower, nil)},
		}
	},
})

var _ = apitest.AddRows(scopedPlacesWithoutText, "scopedPlacesWithoutText", map[string]string{
	"GET /api/v2/agents/{session_id}/messages items[].reply_block": scopedFirstMessage,
	"GET /api/v2/broadcasts/{id} recipients[].message.reply_block": scopedFirstMessage,
	"GET /api/v2/issues/{key}/messages items[].reply_block":        scopedFirstMessage,
	"GET /api/v2/issues/{key}/message-threads items[].reply_block": scopedFirstMessage,
	"GET /api/v2/issues/{key}/comment-threads items[].reply_block": scopedFirstComment,
	"GET /api/v2/messages/{id} reply_block":                        scopedThreadRoot,
})
