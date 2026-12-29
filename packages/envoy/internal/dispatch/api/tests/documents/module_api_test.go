//go:build testhooks

package documents_test

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(scopedReadForms, "scopedReadForms", map[string][]string{
	"GET /api/v2/me/inbox": {"", "unread threads", "waiting on anyone", "waiting on one person", "one issue",
		"one document", "one type", "at a cut", "counts", "waiting on a login nobody signed in as", "two owners"},
	"GET /api/v2/me/threads": {"", "replies and agents"},
})

var _ = apitest.AddRows(scopedReadInventoryByModule, "scopedReadInventoryByModule", map[string]func() []scopedRead{
	"api": func() []scopedRead {
		meInbox := func(query string) func(*scopedReadFixture) string {
			return scopedFixed("/api/v2/me/inbox" + query)
		}
		meInboxTexts := scopedNames("aS", "aSr", "aD2", "aD2r", "cS", "cSr", "mS", "mSb")
		askAndComment := []string{"ask", "comment"}
		every := scopedEveryKind
		return []scopedRead{
			{route: "/api/v2/me/inbox", kinds: every(), target: meInbox(""),
				texts: scopedMeInboxItems, expect: meInboxTexts, authorOnly: true, etag: true},
			{route: "/api/v2/me/inbox", form: "unread threads", kinds: every(), target: meInbox("?state=unread"),
				texts: scopedMeInboxItems, expect: scopedNames("aS", "aSr", "cS", "cSr", "mS", "mSb"), authorOnly: true, etag: true},
			{route: "/api/v2/me/inbox", form: "waiting on anyone", kinds: every(), target: meInbox("?waiting_on=anyone"),
				texts: scopedMeInboxItems, expect: scopedNames("aS", "aSr", "aD2", "aD2r", "aD3", "cD3", "cD3b", "mS", "mSb"),
				authorOnly: true, etag: true},
			{route: "/api/v2/me/inbox", form: "waiting on one person", kinds: every(), target: meInbox("?waiting_on=bob"),
				texts: scopedMeInboxItems, expect: scopedNames("aH", "aHr", "cS", "cSr", "mS", "mSb"), authorOnly: true, etag: true},
			{route: "/api/v2/me/inbox", form: "one issue", kinds: every(), target: func(f *scopedReadFixture) string {
				return "/api/v2/me/inbox?issue=" + f.issue
			}, texts: scopedMeInboxItems, expect: meInboxTexts, authorOnly: true, etag: true},
			{route: "/api/v2/me/inbox", form: "one document", kinds: askAndComment, target: func(f *scopedReadFixture) string {
				return "/api/v2/me/inbox?waiting_on=anyone&artifact=" + f.project
			}, texts: scopedMeInboxItems, expect: scopedNames("aP", "aPr"), etag: true},
			{route: "/api/v2/me/inbox", form: "one type", kinds: []string{"comment", "message"}, target: meInbox("?type=thread"),
				texts: scopedMeInboxThreads, expect: scopedNames("cS", "cSr", "mS", "mSb"), authorOnly: true, etag: true},
			{route: "/api/v2/me/inbox", form: "at a cut", kinds: askAndComment, target: scopedAtCut(meInbox("")),
				texts: scopedMeInboxAsks, expect: scopedNames("aS", "aSr", "aD2", "aD2r", "aD3"), authorOnly: true, asOf: true},
			{route: "/api/v2/me/inbox", form: "counts", target: meInbox("?shape=counts"), countsOnly: true, etag: true},
			{route: "/api/v2/me/inbox", form: "waiting on a login nobody signed in as",
				target: meInbox("?waiting_on=nobody@example.com"), status: http.StatusBadRequest, refusal: true},
			{route: "/api/v2/me/inbox", form: "two owners", target: func(f *scopedReadFixture) string {
				return "/api/v2/me/inbox?issue=" + f.issue + "&artifact=" + f.project
			}, status: http.StatusBadRequest, refusal: true},
			{route: "/api/v2/me/threads", kinds: every(), target: scopedFixed("/api/v2/me/threads?limit=200"),
				texts: scopedReplyItems, expect: scopedMyThreads(), authorOnly: true},
			{route: "/api/v2/me/threads", form: "replies and agents", kinds: every(),
				target: scopedFixed("/api/v2/me/threads?kind=reply,agent&limit=200"), texts: scopedReplyItems, expect: scopedMyThreads(), authorOnly: true},
		}
	},
})
