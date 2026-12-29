//go:build testhooks

package documents_test

import (
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(scopedReadForms, "scopedReadForms", map[string][]string{
	"GET /api/v2/issues/{key}/decisions": {"open questions"},
	"GET /api/v2/references": {"the texts linking to an issue", "the blocks of texts linking to an issue", "a comment",
		"a comment on the reserved document", "a short comment id", "a short ask id", "a short message id"},
	"GET /api/v2/issues/{key}/references": {"linked from"},
	"GET /api/v2/nodes":                   {"a person"},
})

var _ = apitest.AddRows(scopedReadInventoryByModule, "scopedReadInventoryByModule", map[string]func() []scopedRead{
	"graph": func() []scopedRead {
		comment := []string{"comment"}
		ask := []string{"ask"}
		message := []string{"message"}
		every := scopedEveryKind
		return []scopedRead{
			{route: "/api/v2/issues/{key}/decisions", form: "open questions", kinds: ask,
				target: scopedIssueV2("/decisions?include=open_questions"),
				texts: []scopedTextAt{{path: "open_questions[]", kind: "ask"}, {path: "items[]", id: scopedReadHolder},
					{path: "open_questions[].thread.replies[]", kind: "comment"},
					{path: "open_questions[].thread.replies[].reply_block", id: scopedReadHolder}},
				expect: scopedNames("bq1", "bq2")},
			{route: "/api/v2/references", form: "the texts linking to an issue", kinds: every(),
				target: scopedTarget("/api/v2/references", "&limit=200"), texts: scopedGraphNodesV2, expect: scopedMentioning()},
			{route: "/api/v2/references", form: "the blocks of texts linking to an issue",
				kinds: []string{"comment", "message"},
				target: func(f *scopedReadFixture) string {
					return "/api/v2/references?to=" + url.QueryEscape("dispatch://"+f.blockTarget) + "&limit=200"
				},
				texts: scopedGraphNodesV2, expect: scopedNames("cB2", "cB3", "mB")},
			{route: "/api/v2/references", form: "a comment", kinds: comment,
				target: scopedReferenceTo("/api/v2/references", "cS", ""), texts: scopedGraphNodesV2, expect: scopedNames("cS")},
			{route: "/api/v2/references", form: "a comment on the reserved document", kinds: comment,
				target: scopedReferenceTo("/api/v2/references", "cD3", ""), texts: scopedGraphNodesV2, expect: scopedNames("cD3")},
			{route: "/api/v2/references", form: "a short comment id", kinds: comment, status: http.StatusConflict,
				target: scopedShortReference("/api/v2/references", "comment", scopedReadCommentPrefix), texts: scopedCandidates, expect: scopedNames("pc1", "pc2")},
			{route: "/api/v2/references", form: "a short ask id", kinds: ask, status: http.StatusConflict,
				target: scopedShortReference("/api/v2/references", "ask", scopedReadAskPrefix), texts: scopedCandidates, expect: scopedNames("pa1", "pa2")},
			{route: "/api/v2/references", form: "a short message id", kinds: message, status: http.StatusConflict,
				target: scopedShortReference("/api/v2/references", "message", scopedReadMessagePrefix), texts: scopedCandidates, expect: scopedNames("pm1", "pm2")},
			{route: "/api/v2/issues/{key}/references", form: "linked from", kinds: every(),
				target: func(f *scopedReadFixture) string {
					return "/api/v2/issues/" + f.target + "/references?relation=linked_from&limit=200"
				},
				texts: []scopedTextAt{{path: "items[].node"}}, expect: scopedMentioning(), etag: true},
			{route: "/api/v2/nodes", form: "a person", kinds: comment, target: scopedFixed("/api/v2/nodes?person=alice&limit=200"),
				texts: []scopedTextAt{{path: "items[]"}}, expect: scopedNames("cS", "cD2", "cD3")},
		}
	},
})
