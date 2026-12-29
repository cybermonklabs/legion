//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(scopedReadForms, "scopedReadForms", map[string][]string{
	"GET /api/v2/artifacts/{id}/events": {"", "a short id"},
})

var _ = apitest.AddRows(scopedReadInventoryByModule, "scopedReadInventoryByModule", map[string]func() []scopedRead{
	"documents": func() []scopedRead {
		askAndComment := []string{"ask", "comment"}
		document := []string{scopedReadDocument}
		return []scopedRead{
			{route: "/api/v2/artifacts/{id}/events", kinds: askAndComment, target: scopedProjectV2("/events?limit=200"),
				texts: scopedItemsOfEvents, expect: scopedNames("cP", "cPr", "aP")},
			{route: "/api/v2/artifacts/{id}/events", form: "a short id", kinds: document, status: http.StatusConflict,
				target: scopedFixed("/api/v2/artifacts/" + scopedReadDocumentPrefix + "/events"), texts: scopedDocumentCandidates,
				expect: scopedSharedDocuments()},
		}
	},
})

var _ = apitest.AddRows(contentWriteProbesByModule, "contentWriteProbesByModule", map[string]func(f *contentProbeFixture) []contentWriteProbe{
	"documents": func(f *contentProbeFixture) []contentWriteProbe {
		return []contentWriteProbe{
			// A frozen route's probe has renamed the notes by now, and a rename keeps the slug.
			{"POST /api/v2/issues/{key}/artifacts", f.notes.ID, http.StatusCreated,
				f.request(http.MethodPost, "/api/v2/issues/"+f.issueKey+"/artifacts", map[string]string{"name": f.notes.Slug, "content": "Notes, uploaded at v2.\n"})},
			{"POST /api/v2/projects/{key}/artifacts", f.projectNotes.ID, http.StatusCreated,
				f.request(http.MethodPost, "/api/v2/projects/TEST/artifacts", map[string]string{"name": "project-notes.md", "content": "Project notes at v2.\n"})},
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
