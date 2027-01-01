//go:build testhooks

package documents_test

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(deletedDocumentAnswers, "deletedDocumentAnswers", map[string]deletedDocumentAnswer{
	"GET /api/v2/me/marks/{kind}/{id}":   answer410,
	"PATCH /api/v2/me/marks/{kind}/{id}": answer410,
	"GET /api/v2/me/marks":               answerListed,
	"PATCH /api/v2/me/marks":             answer410,
})

var _ = apitest.AddRows(deletedRoutes, "deletedRoutes", map[string]deletedRoute{
	"GET /api/v2/me/marks/{kind}/{id}": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/me/marks/document/" + s.artifact.ID
	}, nil),
	"PATCH /api/v2/me/marks/{kind}/{id}": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/me/marks/document/" + s.artifact.ID
	}, fixed(map[string]any{"read_version": 1})),
	"GET /api/v2/me/marks": sentAt(bothDocuments, fixedTarget("/api/v2/me/marks?kind=document"), nil),
	"PATCH /api/v2/me/marks": sentAt(bothDocuments, fixedTarget("/api/v2/me/marks"), func(_ *deletedFixture, s deletedSubject) any {
		return map[string]any{"items": []map[string]any{{"kind": "document", "id": s.artifact.ID, "read_version": 1}}}
	}),
})

var _ = contentWriteProbesByModule.Add("contentWriteProbesByModule", map[string]func(f *contentProbeFixture) []contentWriteProbe{
	"api": func(f *contentProbeFixture) []contentWriteProbe {
		return []contentWriteProbe{
			{"PATCH /api/v2/me/marks/{kind}/{id}", f.questions.ID, http.StatusOK,
				f.request(http.MethodPatch, "/api/v2/me/marks/ask/"+f.snoozed, map[string]any{"snoozed_until": f.snoozedUntil})},
			{"PATCH /api/v2/me/marks/{kind}/{id}", f.questions.ID, http.StatusOK,
				f.request(http.MethodPatch, "/api/v2/me/marks/ask/"+f.snoozed, map[string]any{"snoozed_until": nil})},
		}
	},
})

var _ = apitest.AddRows(deletedListings, "deletedListings", map[string]deletedListing{
	"GET /api/v2/me/marks": {listedIn("items"), true},
})

var _ = scopedReadInventoryByModule.Add("scopedReadInventoryByModule", map[string][]scopedRead{
	"api": {
		{route: "/api/v2/me/inbox", kinds: scopedEveryKind(), target: scopedMeInbox(""),
			texts: scopedMeInboxItems, expect: scopedMeInboxTexts(), authorOnly: true, etag: true},
		{route: "/api/v2/me/inbox", form: "unread threads", kinds: scopedEveryKind(), target: scopedMeInbox("?state=unread"),
			texts: scopedMeInboxItems, expect: scopedNames("aS", "aSr", "cS", "cSr", "mS", "mSb"), authorOnly: true, etag: true},
		{route: "/api/v2/me/inbox", form: "waiting on anyone", kinds: scopedEveryKind(), target: scopedMeInbox("?waiting_on=anyone"),
			texts: scopedMeInboxItems, expect: scopedNames("aS", "aSr", "aD2", "aD2r", "aD3", "cD3", "cD3b", "mS", "mSb"),
			authorOnly: true, etag: true},
		{route: "/api/v2/me/inbox", form: "waiting on one person", kinds: scopedEveryKind(), target: scopedMeInbox("?waiting_on=bob"),
			texts: scopedMeInboxItems, expect: scopedNames("aH", "aHr", "cS", "cSr", "mS", "mSb"), authorOnly: true, etag: true},
		{route: "/api/v2/me/inbox", form: "one issue", kinds: scopedEveryKind(), target: func(f *scopedReadFixture) string {
			return "/api/v2/me/inbox?issue=" + f.issue
		}, texts: scopedMeInboxItems, expect: scopedMeInboxTexts(), authorOnly: true, etag: true},
		{route: "/api/v2/me/inbox", form: "one document", kinds: []string{"ask", "comment"}, target: func(f *scopedReadFixture) string {
			return "/api/v2/me/inbox?waiting_on=anyone&artifact=" + f.project
		}, texts: scopedMeInboxItems, expect: scopedNames("aP", "aPr"), etag: true},
		{route: "/api/v2/me/inbox", form: "one type", kinds: []string{"comment", "message"}, target: scopedMeInbox("?type=thread"),
			texts: scopedMeInboxThreads, expect: scopedNames("cS", "cSr", "mS", "mSb"), authorOnly: true, etag: true},
		{route: "/api/v2/me/inbox", form: "at a cut", kinds: []string{"ask", "comment"}, target: scopedAtCut(scopedMeInbox("")),
			texts: scopedMeInboxAsks, expect: scopedNames("aS", "aSr", "aD2", "aD2r", "aD3"), authorOnly: true, asOf: true},
		{route: "/api/v2/me/inbox", form: "counts", target: scopedMeInbox("?shape=counts"), countsOnly: true, etag: true},
		{route: "/api/v2/me/inbox", form: "waiting on a login nobody signed in as",
			target: scopedMeInbox("?waiting_on=nobody@example.com"), status: http.StatusBadRequest, refusal: true},
		{route: "/api/v2/me/inbox", form: "two owners", target: func(f *scopedReadFixture) string {
			return "/api/v2/me/inbox?issue=" + f.issue + "&artifact=" + f.project
		}, status: http.StatusBadRequest, refusal: true},
		{route: "/api/v2/me/threads", kinds: scopedEveryKind(), target: scopedFixed("/api/v2/me/threads?limit=200"),
			texts: scopedReplyItems, expect: scopedMyThreads(), authorOnly: true},
		{route: "/api/v2/me/threads", form: "replies and agents", kinds: scopedEveryKind(),
			target: scopedFixed("/api/v2/me/threads?kind=reply,agent&limit=200"), texts: scopedReplyItems, expect: scopedMyThreads(), authorOnly: true},
	},
})

func scopedMeInbox(query string) func(*scopedReadFixture) string {
	return scopedFixed("/api/v2/me/inbox" + query)
}

func scopedMeInboxTexts() []string {
	return scopedNames("aS", "aSr", "aD2", "aD2r", "cS", "cSr", "mS", "mSb")
}
