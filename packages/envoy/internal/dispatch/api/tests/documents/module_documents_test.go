//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(deletedDocumentAnswers, "deletedDocumentAnswers", map[string]deletedDocumentAnswer{
	"GET /api/v2/artifacts":                                  answerListed,
	"POST /api/v2/artifacts":                                 answer410,
	"GET /api/v2/artifacts/{id}":                             answer410,
	"PATCH /api/v2/artifacts/{id}":                           answer410,
	"GET /api/v2/artifacts/{id}/events":                      answerLive,
	"GET /api/v2/artifacts/{id}/reviews":                     answerLive,
	"POST /api/v2/artifacts/{id}/reviews":                    answer410,
	"POST /api/v2/artifacts/{id}/edits":                      answer410,
	"POST /api/v2/artifacts/{id}/versions":                   answer410,
	"POST /api/v2/artifacts/{id}/plan-reviews":               answer410,
	"POST /api/v2/artifacts/{id}/rebuilds":                   answer410,
	"GET /api/v2/artifacts/{id}/blocks/{block_id}":           answer410,
	"GET /api/v2/artifacts/{id}/changes":                     answer410,
	"GET /api/v2/artifacts/{id}/spec-form":                   answer410,
	"GET /api/v2/artifacts/{id}/versions":                    answer410,
	"GET /api/v2/artifacts/{id}/versions/{number}":           answer410,
	"GET /api/v2/artifacts/{id}/subscribers":                 answer410,
	"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}": answer410,
	"GET /api/v2/issues/{key}/artifacts":                     answerListed,
	"GET /api/v2/projects/{key}/artifacts":                   answerListed,
	"POST /api/v2/issues/{key}/artifacts":                    answer410,
	"POST /api/v2/projects/{key}/artifacts":                  answer410,
	"POST /api/v2/definitions":                               answer410,
})

var _ = apitest.AddRows(deletedRoutes, "deletedRoutes", map[string]deletedRoute{
	"GET /api/v2/artifacts":                                  sentAt(bothDocuments, artifactsOfItsOwner, nil),
	"POST /api/v2/artifacts":                                 sentAt(bothDocuments, uploadsOfItsOwner, upload),
	"GET /api/v2/artifacts/{id}":                             byID("v2", "", nil),
	"PATCH /api/v2/artifacts/{id}":                           byID("v2", "", rename),
	"GET /api/v2/artifacts/{id}/events":                      byID("v2", "/events", nil),
	"GET /api/v2/artifacts/{id}/reviews":                     byID("v2", "/reviews", nil),
	"POST /api/v2/artifacts/{id}/reviews":                    byID("v2", "/reviews", fixed(walkReview)),
	"POST /api/v2/artifacts/{id}/edits":                      byID("v2", "/edits", fixed(walkEdit)),
	"POST /api/v2/artifacts/{id}/versions":                   byID("v2", "/versions", fixed(walkVersion)),
	"POST /api/v2/artifacts/{id}/plan-reviews":               byID("v2", "/plan-reviews", fixed(map[string]any{"version": 1})),
	"POST /api/v2/artifacts/{id}/rebuilds":                   byID("v2", "/rebuilds", fixed(map[string]any{})),
	"GET /api/v2/artifacts/{id}/blocks/{block_id}":           byID("v2", "/blocks/{block_id}", nil),
	"GET /api/v2/artifacts/{id}/changes":                     byID("v2", "/changes?version_from=1&version_to=2", nil),
	"GET /api/v2/artifacts/{id}/spec-form":                   byID("v2", "/spec-form", nil),
	"GET /api/v2/artifacts/{id}/versions":                    byID("v2", "/versions", nil),
	"GET /api/v2/artifacts/{id}/versions/{number}":           byID("v2", "/versions/1", nil),
	"GET /api/v2/artifacts/{id}/subscribers":                 byID("v2", "/subscribers", nil),
	"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}": byID("v2", "/subscribers/ses-walk-0123456789", nil),
	"GET /api/v2/issues/{key}/artifacts":                     sentAt(issueDocument, issueTarget("v2", "/artifacts"), nil),
	"GET /api/v2/projects/{key}/artifacts":                   sentAt(bothDocuments, projectTarget("v2", "/artifacts"), nil),
	"POST /api/v2/issues/{key}/artifacts":                    sentAt(issueDocument, issueTarget("v2", "/artifacts"), upload),
	"POST /api/v2/projects/{key}/artifacts":                  sentAt(projectOnly, projectTarget("v2", "/artifacts"), upload),
	"POST /api/v2/definitions": sentAt(bothDocuments, fixedTarget("/api/v2/definitions"), func(_ *deletedFixture, s deletedSubject) any {
		return map[string]any{"ask_id": s.ask, "words": []string{"store"}}
	}),
})

var _ = apitest.AddRows(deletedListings, "deletedListings", map[string]deletedListing{
	"GET /api/v2/artifacts":                {listedIn("items"), true},
	"GET /api/v2/issues/{key}/artifacts":   {listedIn("items"), true},
	"GET /api/v2/projects/{key}/artifacts": {listedIn("items"), true},
})

var _ = scopedReadInventoryByModule.Add("scopedReadInventoryByModule", map[string][]scopedRead{
	"documents": {
		{route: "/api/v2/artifacts/{id}/events", kinds: []string{"ask", "comment"}, target: scopedProjectV2("/events?limit=200"),
			texts: scopedItemsOfEvents, expect: scopedNames("cP", "cPr", "aP")},
		{route: "/api/v2/artifacts/{id}/events", form: "a short id", kinds: []string{scopedReadDocument}, status: http.StatusConflict,
			target: scopedFixed("/api/v2/artifacts/" + scopedReadDocumentPrefix + "/events"), texts: scopedDocumentCandidates,
			expect: scopedSharedDocuments()},
	},
})

var _ = contentWriteProbesByModule.Add("contentWriteProbesByModule", map[string]func(f *contentProbeFixture) []contentWriteProbe{
	"documents": func(f *contentProbeFixture) []contentWriteProbe {
		return []contentWriteProbe{
			{"POST /api/v2/issues/{key}/artifacts", f.notes.ID, http.StatusCreated,
				f.replacement("/api/v2/issues/"+f.issueKey+"/artifacts", f.notes, "Notes, uploaded at v2.\n")},
			{"POST /api/v2/projects/{key}/artifacts", f.projectNotes.ID, http.StatusCreated,
				f.replacement("/api/v2/projects/TEST/artifacts", f.projectNotes, "Project notes at v2.\n")},
			{"POST /api/v2/artifacts", f.notes.ID, http.StatusCreated,
				f.replacement("/api/v2/artifacts?issue="+f.issueKey, f.notes, "Notes, uploaded at the one address.\n")},
			{"POST /api/v2/artifacts/{id}/edits", f.spec, http.StatusOK,
				f.request(http.MethodPost, "/api/v2/artifacts/"+f.spec+"/edits", f.insert("Added at v2."))},
			{"POST /api/v2/artifacts/{id}/rebuilds", f.rebuiltV2, http.StatusOK,
				f.request(http.MethodPost, "/api/v2/artifacts/"+f.rebuiltV2+"/rebuilds", map[string]any{"markdown": "Rebuilt at v2.\n"})},
			{"PATCH /api/v2/artifacts/{id}", f.notes.ID, http.StatusOK,
				f.request(http.MethodPatch, "/api/v2/artifacts/"+f.notes.ID, map[string]string{"name": "Notes again"})},
			{"DELETE /api/v2/artifacts/{id}", f.removedV2.ID, http.StatusNoContent,
				f.request(http.MethodDelete, "/api/v2/artifacts/"+f.removedV2.ID, nil)},
			{"POST /api/v2/artifacts/{id}/versions", f.spec, http.StatusCreated,
				f.request(http.MethodPost, "/api/v2/artifacts/"+f.spec+"/versions", map[string]string{"summary": "Named at v2"})},
			{"POST /api/v2/artifacts/{id}/reviews", f.reviewed.ID, http.StatusCreated,
				f.request(http.MethodPost, "/api/v2/artifacts/"+f.reviewed.ID+"/reviews", map[string]any{"state": "approved"})},
			{"POST /api/v2/artifacts/{id}/plan-reviews", f.plan.ID, http.StatusCreated,
				f.request(http.MethodPost, "/api/v2/artifacts/"+f.plan.ID+"/plan-reviews", map[string]any{"version": 1})},
			{"POST /api/v1/artifacts/{id}/restores", f.notes.ID, http.StatusConflict,
				f.request(http.MethodPost, "/api/v1/artifacts/"+f.notes.ID+"/restores", nil)},
			{"POST /api/v2/artifacts/{id}/restores", f.notes.ID, http.StatusConflict,
				f.request(http.MethodPost, "/api/v2/artifacts/"+f.notes.ID+"/restores", nil)},
			{"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}", f.projectNotes.ID, http.StatusAccepted, func(t *testing.T) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, f.handler, http.MethodDelete, "/api/v2/artifacts/"+f.projectNotes.ID+"/subscribers/"+f.tour.SubscribeToDocument(t, f.projectNotes.ID), nil, "alice")
			}},
		}
	},
})

func artifactsOfItsOwner(f *deletedFixture, s deletedSubject) string {
	if s.artifact.IssueKey != nil {
		return "/api/v2/artifacts?issue=" + f.issue
	}
	return "/api/v2/artifacts?project=" + f.project
}

func uploadsOfItsOwner(f *deletedFixture, s deletedSubject) string {
	if s.kind == deletedProjectDocument {
		return "/api/v2/artifacts?project=" + f.project
	}
	return "/api/v2/artifacts?issue=" + f.issue
}
