//go:build testhooks

package artifacts_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
)

func TestByIdTextOfAMissingDocumentAnswersTextNotFound(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Texts read by id", "# Spec\n")
	owner := "/api/v1/issues/" + issue.Key
	live := apitest.UploadDocument(t, handler, owner, "Live notes", "# Live\n\nWritten in.\n").Artifact
	removed := apitest.EmptyDocument(t, handler, issue.Key, "Removed notes")
	apitest.RemovedDocument(t, handler, removed.ID)

	for _, missing := range []struct{ what, id string }{
		{what: "an id no document had", id: "00000000-0000-4000-8000-000000000000"},
		{what: "a removed document", id: removed.ID},
		{what: "a short id no document carries", id: "ffffffff"},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+missing.id+"/text", nil, "alice")
		code, text := testserver.RefusalOf(t, response)
		const kept = "This document was removed. Edits saved in this browser are kept: reload, then open the Inbox to copy or discard them."
		if response.Code != http.StatusNotFound || code != "ARTIFACT_TEXT_NOT_FOUND" || text != kept {
			t.Fatalf("the by-id text of %s: status=%d body=%s, want 404 ARTIFACT_TEXT_NOT_FOUND %q", missing.what, response.Code, response.Body.String(), kept)
		}
	}
	for _, other := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/artifacts/" + removed.ID},
		{http.MethodGet, "/api/v2/artifacts/" + removed.ID},
		{http.MethodDelete, "/api/v1/artifacts/" + removed.ID},
		{http.MethodDelete, "/api/v2/artifacts/" + removed.ID},
	} {
		response := apitest.DispatchRequest(t, handler, other.method, other.path, nil, "alice")
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusNotFound || code != "ARTIFACT_NOT_FOUND" {
			t.Fatalf("%s %s of the removed document: status=%d body=%s, want 404 ARTIFACT_NOT_FOUND", other.method, other.path, response.Code, response.Body.String())
		}
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+live.ID+"/text", nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("the by-id text of a live document: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	bySlug := apitest.DispatchRequest(t, handler, http.MethodGet, owner+"/artifacts/"+removed.Slug+"/text", nil, "alice")
	if code, _ := testserver.RefusalOf(t, bySlug); bySlug.Code != http.StatusNotFound || code != "ARTIFACT_NOT_FOUND" {
		t.Fatalf("the text of the removed document by its slug: status=%d body=%s, want 404 ARTIFACT_NOT_FOUND", bySlug.Code, bySlug.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestAByIdTextReadWhoseDocumentGoesMidReadAnswersTextNotFound(t *testing.T) {
	t.Parallel()
	gone := fmt.Errorf("read the document's count of deletes: %w", pgx.ErrNoRows)
	byID := httptest.NewRequest(http.MethodGet, "/api/v1/artifacts/0193b4c2-7d1e-7a00-8000-000000000001/text", nil)
	response := httptest.NewRecorder()
	api.ServerWriteHandlerErrorForTest((&api.ServerForTest{Server: &core.Server{}}), response, byID, documents.TextNotFoundForTest(gone))
	code, text := testserver.RefusalOf(t, response)
	const kept = "This document was removed. Edits saved in this browser are kept: reload, then open the Inbox to copy or discard them."
	if response.Code != http.StatusNotFound || code != "ARTIFACT_TEXT_NOT_FOUND" || text != kept {
		t.Fatalf("the by-id read of a document whose row went mid-read answered %d %s, want 404 ARTIFACT_TEXT_NOT_FOUND %q",
			response.Code, response.Body.String(), kept)
	}
	other := errors.New("the database went away")
	if err := documents.TextNotFoundForTest(other); err != other {
		t.Fatalf("an error that is no missing row became %v, want it as it was", err)
	}
}
