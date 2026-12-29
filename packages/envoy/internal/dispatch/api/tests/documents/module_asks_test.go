//go:build testhooks

package documents_test

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(scopedReadForms, "scopedReadForms", map[string][]string{
	"GET /api/v2/artifacts/{id}/asks": {"", "with threads", "a short id"},
	"GET /api/v2/issues/{key}/asks":   {"", "with threads"},
	"GET /api/v2/asks/{id}": {"an ask on the spec", "an ask on the spec with its thread", "a block ask with its thread",
		"an ask on the reserved document", "a short id"},
	"GET /api/v2/asks": {"", "open with threads", "waiting on me", "a short source", "a short ask source",
		"a short message source", "waiting on a login nobody signed in as"},
	"GET /api/v2/me/answers": {""},
})

var _ = apitest.AddRows(scopedReadInventoryByModule, "scopedReadInventoryByModule", map[string]func() []scopedRead{
	"asks": func() []scopedRead {
		comment := []string{"comment"}
		ask := []string{"ask"}
		message := []string{"message"}
		askAndComment := []string{"ask", "comment"}
		document := []string{scopedReadDocument}
		return []scopedRead{
			{route: "/api/v2/artifacts/{id}/asks", kinds: ask, target: scopedProjectV2("/asks"),
				texts: scopedAskItems, expect: scopedNames("aP", "bp1")},
			{route: "/api/v2/artifacts/{id}/asks", form: "with threads", kinds: askAndComment,
				target: scopedProjectV2("/asks?include=thread"), texts: scopedAskItems, expect: scopedNames("aP", "aPr", "bp1")},
			{route: "/api/v2/artifacts/{id}/asks", form: "a short id", kinds: document, status: http.StatusConflict,
				target: scopedFixed("/api/v2/artifacts/" + scopedReadDocumentPrefix + "/asks"), texts: scopedDocumentCandidates,
				expect: scopedSharedDocuments()},
			{route: "/api/v2/issues/{key}/asks", kinds: ask, target: scopedIssueV2("/asks?limit=200"),
				texts: scopedAskItems, expect: append(slices.Clone(scopedOpenAsks()), "bq2")},
			{route: "/api/v2/issues/{key}/asks", form: "with threads", kinds: askAndComment,
				target: scopedIssueV2("/asks?include=thread&limit=20"), texts: scopedAskItems, expect: scopedAskThreads()},
			{route: "/api/v2/asks/{id}", form: "an ask on the spec", kinds: ask,
				target: scopedItem("/api/v2/asks/", "aS", ""), texts: scopedAskThreadV2, expect: scopedNames("aS")},
			{route: "/api/v2/asks/{id}", form: "an ask on the spec with its thread", kinds: askAndComment,
				target: scopedItem("/api/v2/asks/", "aS", "?include=thread"), texts: scopedAskThreadV2, expect: scopedNames("aS", "aSr")},
			{route: "/api/v2/asks/{id}", form: "a block ask with its thread", kinds: askAndComment,
				target: scopedItem("/api/v2/asks/", "bn1", "?include=thread"), texts: scopedAskThreadV2, expect: scopedNames("bn1", "bn1a")},
			{route: "/api/v2/asks/{id}", form: "an ask on the reserved document", kinds: ask,
				target: scopedItem("/api/v2/asks/", "aD3", ""), texts: scopedAskThreadV2, expect: scopedNames("aD3")},
			{route: "/api/v2/asks/{id}", form: "a short id", kinds: ask, status: http.StatusConflict,
				target: scopedFixed("/api/v2/asks/" + scopedReadAskPrefix), texts: scopedCandidates, expect: scopedNames("pa1", "pa2")},
			{route: "/api/v2/asks", kinds: ask, target: scopedFixed("/api/v2/asks?limit=200"), texts: scopedAskItems,
				expect: scopedNames("aS", "aD3")},
			{route: "/api/v2/asks", form: "open with threads", kinds: askAndComment,
				target: scopedFixed("/api/v2/asks?state=open&include=thread&limit=20"), texts: scopedAskItems,
				expect: scopedNames("aS", "aSr", "aD2", "aD3", "bq1", "bn1", "bn1a", "aP")},
			{route: "/api/v2/asks", form: "waiting on me", kinds: askAndComment,
				target: scopedFixed("/api/v2/asks?state=open&include=thread&waiting_on=me&limit=20"), texts: scopedAskItems,
				expect: scopedAskThreads(), authorOnly: true},
			{route: "/api/v2/asks", form: "a short source", kinds: comment, status: http.StatusConflict,
				target: scopedFixed("/api/v2/asks?source=comment:" + scopedReadCommentPrefix), texts: scopedCandidates,
				expect: scopedNames("pc1", "pc2")},
			{route: "/api/v2/asks", form: "a short ask source", kinds: ask, status: http.StatusConflict,
				target: scopedFixed("/api/v2/asks?source=ask:" + scopedReadAskPrefix), texts: scopedCandidates,
				expect: scopedNames("pa1", "pa2")},
			{route: "/api/v2/asks", form: "a short message source", kinds: message, status: http.StatusConflict,
				target: scopedFixed("/api/v2/asks?source=message:" + scopedReadMessagePrefix), texts: scopedCandidates,
				expect: scopedNames("pm1", "pm2")},
			{route: "/api/v2/asks", form: "waiting on a login nobody signed in as", status: http.StatusBadRequest, refusal: true,
				target: scopedFixed("/api/v2/asks?waiting_on=mallory")},
			{route: "/api/v2/me/answers", kinds: askAndComment, target: scopedFixed("/api/v2/me/answers?limit=200"),
				texts: scopedAnswerItems, expect: scopedMyAnswers(), authorOnly: true},
		}
	},
})

var _ = apitest.AddRows(contentWriteProbesByModule, "contentWriteProbesByModule", map[string]func(f *contentProbeFixture) []contentWriteProbe{
	"asks": func(f *contentProbeFixture) []contentWriteProbe {
		const askFollowerV2 = "session-probe-follows-v2"
		return []contentWriteProbe{
			{"PATCH /api/v2/asks/{id}", f.spec, http.StatusOK,
				f.request(http.MethodPatch, "/api/v2/asks/"+f.askID, map[string]string{"question": "Which one, at v2?"})},
			{"POST /api/v2/artifacts/{id}/approval-requests", f.notes.ID, http.StatusCreated,
				f.request(http.MethodPost, "/api/v2/artifacts/"+f.notes.ID+"/approval-requests", map[string]any{"summary": "Approve the notes."})},
			{"POST /api/v2/artifacts/{id}/asks", f.projectNotes.ID, http.StatusCreated,
				f.request(http.MethodPost, "/api/v2/artifacts/"+f.projectNotes.ID+"/asks", map[string]any{"question": "Which way do the notes go, at v2?"})},
			{"PUT /api/v2/asks/{id}/followers/{session_id}", f.questions.ID, http.StatusOK,
				f.request(http.MethodPut, "/api/v2/asks/"+f.followedV2+"/followers/"+askFollowerV2, nil)},
			{"DELETE /api/v2/asks/{id}/followers/{session_id}", f.questions.ID, http.StatusNoContent,
				f.request(http.MethodDelete, "/api/v2/asks/"+f.followedV2+"/followers/"+askFollowerV2, nil)},
			{"PUT /api/v2/asks/{id}/state", f.questions.ID, http.StatusOK,
				f.request(http.MethodPut, "/api/v2/asks/"+f.question("moved_v2")+"/state", map[string]any{"state": "answered", "selected": []string{"Postgres"}, "expected_edited_at": nil})},
			{"POST /api/v1/asks/{id}/rewrites", f.rewrites.ID, http.StatusAccepted,
				f.request(http.MethodPost, "/api/v1/asks/"+f.rewritten("rewritten_v1")+"/rewrites", nil)},
			{"POST /api/v2/asks/{id}/rewrites", f.rewrites.ID, http.StatusAccepted,
				f.request(http.MethodPost, "/api/v2/asks/"+f.rewritten("rewritten_v2")+"/rewrites", nil)},
			{"POST /api/v1/asks/{id}/instructed-rewrites", f.rewrites.ID, http.StatusAccepted,
				f.instructedRewrite("v1", f.rewritten("instructed_v1"))},
			{"POST /api/v2/asks/{id}/instructed-rewrites", f.rewrites.ID, http.StatusAccepted,
				f.instructedRewrite("v2", f.rewritten("instructed_v2"))},
		}
	},
})
