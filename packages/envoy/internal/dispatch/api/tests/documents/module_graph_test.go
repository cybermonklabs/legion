//go:build testhooks

package documents_test

import (
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

var _ = apitest.AddRows(deletedDocumentAnswers, "deletedDocumentAnswers", map[string]deletedDocumentAnswer{
	"GET /api/v2/artifacts/{id}/references":               answerLive,
	"GET /api/v2/issues/{key}/decisions":                  answerListed,
	"PUT /api/v2/issues/{key}/decisions/{block_id}/state": answer410,
	"GET /api/v2/references":                              answerLive,
	"GET /api/v2/issues/{key}/references":                 answerLive,
	"GET /api/v2/block-links":                             answerLive,
	"GET /api/v2/reference-targets":                       answerLive,
	"GET /api/v2/nodes":                                   answerLive,
	"GET /api/v2/lenses":                                  answerLive,
	"POST /api/v2/issues/{key}/lenses":                    answer410,
	"POST /api/v2/issues/{key}/nodes/{id}/findings":       answer410,
	"POST /api/v2/issues/{key}/risks":                     answer410,
	"PUT /api/v2/issues/{key}/nodes/{id}/state":           answer410,
	"POST /api/v2/issues/{key}/nodes/{id}/pointers":       answer410,
	"POST /api/v2/issues/{key}/node-operations":           answer410,
})

var _ = apitest.AddRows(deletedRoutes, "deletedRoutes", map[string]deletedRoute{
	"GET /api/v2/artifacts/{id}/references": byID("v2", "/references", nil),
	"GET /api/v2/issues/{key}/decisions":    sentAt(decisionsOnly, issueTarget("v2", "/decisions"), nil),
	"PUT /api/v2/issues/{key}/decisions/{block_id}/state": sentAt(decisionsOnly, func(f *deletedFixture, s deletedSubject) string {
		return "/api/v2/issues/" + f.issue + "/decisions/" + s.decision + "/state"
	}, fixed(map[string]any{"state": "kept", "text_sha256": walkDigest})),
	"GET /api/v2/references": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/references?to=" + url.QueryEscape(s.ref)
	}, nil),
	"GET /api/v2/issues/{key}/references": sentAt(issueDocument, issueTarget("v2", "/references"), nil),
	"GET /api/v2/block-links": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/block-links?from=" + url.QueryEscape(s.linkRef) + "&to=" + url.QueryEscape(s.ref)
	}, nil),
	"GET /api/v2/reference-targets": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/reference-targets?ref=" + url.QueryEscape(s.ref)
	}, nil),
	"GET /api/v2/nodes": sentAt(issueDocument, fixedTarget("/api/v2/nodes?person=alice"), nil),
	"GET /api/v2/lenses": sentAt(issueDocument, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/lenses?on=" + url.QueryEscape(s.ref)
	}, nil),
	"POST /api/v2/issues/{key}/lenses": sentAt(issueDocument, issueTarget("v2", "/lenses"), func(_ *deletedFixture, s deletedSubject) any {
		return map[string]any{"on": s.ref, "kind": "trade-off"}
	}),
	"POST /api/v2/issues/{key}/nodes/{id}/findings": sentAt(issueDocument, func(f *deletedFixture, s deletedSubject) string {
		return "/api/v2/issues/" + f.issue + apitest.NodePath(s.lens, "findings")
	}, fixed(map[string]any{"text": "A finding the walk adds."})),
	"POST /api/v2/issues/{key}/risks": sentAt(issueDocument, issueTarget("v2", "/risks"), func(_ *deletedFixture, s deletedSubject) any {
		return map[string]any{"lens": s.lens, "heading": "The walk stalls.", "early_warning": "Rows stop.", "prevention": "Batch it."}
	}),
	"PUT /api/v2/issues/{key}/nodes/{id}/state": sentAt(issueDocument, func(f *deletedFixture, s deletedSubject) string {
		return "/api/v2/issues/" + f.issue + apitest.NodePath(s.ref, "state")
	}, fixed(map[string]any{"state": graphstore.StateOvertaken})),
	"POST /api/v2/issues/{key}/node-operations": sentAt(issueDocument, issueTarget("v2", "/node-operations"), func(_ *deletedFixture, s deletedSubject) any {
		return map[string]any{"ops": []map[string]any{{"op": "state", "node": s.ref, "state": graphstore.StateOvertaken}}}
	}),
	"POST /api/v2/issues/{key}/nodes/{id}/pointers": sentAt(issueDocument, func(f *deletedFixture, s deletedSubject) string {
		return "/api/v2/issues/" + f.issue + apitest.NodePath(s.lens, "pointers")
	}, fixed(map[string]any{"kind": graphstore.TupleHasKind, "action": issuekit.PointerRetargetForTest, "from": graphstore.LensKindPreMortem, "to": "trade-off"})),
})

var _ = apitest.AddRows(deletedListings, "deletedListings", map[string]deletedListing{
	"GET /api/v2/issues/{key}/decisions": {decisionsListed, true},
})

var _ = scopedReadInventoryByModule.Add("scopedReadInventoryByModule", map[string][]scopedRead{
	"graph": {
		{route: "/api/v2/issues/{key}/decisions", form: "open questions and entries", kinds: []string{"ask"},
			target: scopedIssueV2("/decisions?include=open_questions,entries"),
			texts: []scopedTextAt{{path: "open_questions[]", kind: "ask"}, {path: "entries[]", id: scopedReadNode},
				{path: "entries[].shaped[].to", id: scopedReadHolder}, {path: "items[]", id: scopedReadHolder},
				{path: "items[].links[].to", id: scopedReadHolder}, {path: "open_questions[].thread.replies[]", kind: "comment"},
				{path: "open_questions[].thread.replies[].reply_block", id: scopedReadHolder}},
			expect: scopedNames("bq1", "bq2", "bn1", "aS", "aD2", "aD3")},
		{route: "/api/v2/references", form: "the texts linking to an issue", kinds: scopedEveryKind(),
			target: scopedTarget("/api/v2/references", "&limit=200"), texts: scopedGraphNodesV2, expect: scopedMentioning()},
		{route: "/api/v2/references", form: "the blocks of texts linking to an issue",
			kinds: []string{"comment"},
			target: func(f *scopedReadFixture) string {
				return "/api/v2/references?to=" + url.QueryEscape("dispatch://"+f.blockTarget) + "&limit=200"
			},
			texts: scopedGraphNodesV2, expect: scopedNames("cB2", "cB3", "mB")},
		{route: "/api/v2/references", form: "a comment", kinds: []string{"comment"},
			target: scopedReferenceTo("/api/v2/references", "cS", ""), texts: scopedGraphNodesV2, expect: scopedNames("cS")},
		{route: "/api/v2/references", form: "a comment on the reserved document", kinds: []string{"comment"},
			target: scopedReferenceTo("/api/v2/references", "cD3", ""), texts: scopedGraphNodesV2, expect: scopedNames("cD3")},
		{route: "/api/v2/references", form: "a short comment id", kinds: []string{"comment"}, status: http.StatusConflict,
			target: scopedShortReference("/api/v2/references", "comment", scopedReadCommentPrefix), texts: scopedCandidates, expect: scopedNames("pc1", "pc2")},
		{route: "/api/v2/references", form: "a short ask id", kinds: []string{"ask"}, status: http.StatusConflict,
			target: scopedShortReference("/api/v2/references", "ask", scopedReadAskPrefix), texts: scopedCandidates, expect: scopedNames("pa1", "pa2")},
		{route: "/api/v2/references", form: "a short message id", kinds: []string{"comment"}, status: http.StatusConflict,
			target: scopedShortReference("/api/v2/references", "message", scopedReadMessagePrefix), texts: scopedCandidates, expect: scopedNames("pm1", "pm2")},
		{route: "/api/v2/issues/{key}/references", form: "linked from", kinds: scopedEveryKind(),
			target: func(f *scopedReadFixture) string {
				return "/api/v2/issues/" + f.target + "/references?relation=linked_from&limit=200"
			},
			texts: []scopedTextAt{{path: "items[].node"}}, expect: scopedMentioning(), etag: true},
		{route: "/api/v2/issues/{key}/references", form: "three lists", kinds: scopedEveryKind(),
			target: func(f *scopedReadFixture) string {
				return "/api/v2/issues/" + f.target + "/references?relation=members,links,linked_from&limit=200"
			},
			texts: []scopedTextAt{{path: "items[].node"}}, expect: scopedMentioning(), etag: true},
		{route: "/api/v2/issues/{key}/references", form: "mentions in", kinds: scopedEveryKind(),
			target: func(f *scopedReadFixture) string {
				return "/api/v2/issues/" + f.target + "/references?relation=mentions_in&limit=200"
			},
			texts: []scopedTextAt{{path: "items[].node"}}, expect: scopedMentioning(), etag: true},
		{route: "/api/v2/nodes", form: "a person", kinds: []string{"comment"}, target: scopedFixed("/api/v2/nodes?person=alice&limit=200"),
			texts: []scopedTextAt{{path: "items[]"}}, expect: scopedNames("cS", "cD2", "cD3")},
		{route: "/api/v2/nodes", form: "the decisions of an issue", kinds: []string{"ask"},
			target: func(f *scopedReadFixture) string { return "/api/v2/nodes?kind=decision&limit=200&issue=" + f.issue },
			texts: []scopedTextAt{{path: "items[].decision", id: scopedReadPart},
				{path: "items[].decision.shaped[].to", id: scopedReadHolder}},
			expect: scopedNames("bq1", "bq2", "bn1", "aS", "aD2", "aD3")},
	},
})

var _ = apitest.AddRows(scopedPlacesWithoutText, "scopedPlacesWithoutText", map[string]string{
	"GET /api/v2/issues/{key}/decisions open_questions[].thread.replies[]":             scopedNoThread,
	"GET /api/v2/issues/{key}/decisions open_questions[].thread.replies[].reply_block": scopedNoThread,
	"GET /api/v2/issues/{key}/decisions entries[].shaped[].to":                         scopedDocumentBlock,
	"GET /api/v2/issues/{key}/decisions items[].links[].to":                            scopedDocumentBlock,
	"GET /api/v2/nodes items[].decision.shaped[].to":                                   scopedDocumentBlock,
})
