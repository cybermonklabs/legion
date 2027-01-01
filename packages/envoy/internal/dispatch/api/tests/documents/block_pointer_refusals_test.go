//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// Each read and write of a document that holds a block whose pointer breaks a rule answers the
// code its route declares for it, 400 INVALID_MARKDOWN, in the live text and in a stored version.
func TestADocumentWhoseBlockPointerBreaksARuleIsRefusedOnEachRouteThatReadsIt(t *testing.T) {
	t.Parallel()
	f := newContentWriteFixture(t)
	anchor := map[string]any{"artifact": "spec", "quote": "Which one"}
	anchored := func() string {
		created := apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v2/issues/"+f.issue+"/comments",
			map[string]any{"body": "On the question.", "anchor": anchor}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("anchor a comment: %d %s", created.Code, created.Body)
		}
		return apitest.DecodeBody[model.Comment](t, created).ID
	}
	patched, saved, deleted := anchored(), anchored(), anchored()
	_, etag := testserver.CommentBodyRead(t, f.handler, saved)

	for _, document := range []string{f.spec, f.projectNotes.ID} {
		apitest.SeedExec(t, f.database, "a stored block pointer that breaks a rule",
			`update artifact_versions set markdown = markdown || $2 where artifact_id = $1::uuid`, document,
			"\n:::plan_task{#stored-task serves=\"bad\"}\nA task.\n:::\n")
		if err := f.deps.Docs.Evict(t.Context(), document); err != nil {
			t.Fatalf("close the room of %s: %v", document, err)
		}
		if err := docs.AppendTaskWithNoRoleForTest(t.Context(), f.database, document); err != nil {
			t.Fatal(err)
		}
	}

	projectNotes := map[string]any{"artifact": f.projectNotes.Slug, "quote": "Project notes"}
	for _, row := range []struct {
		method, path string
		body         any
		ifMatch      string
	}{
		{method: http.MethodGet, path: "artifacts/" + f.spec + "/versions/1?include=blocks"},
		{method: http.MethodPost, path: "issues/" + f.issue + "/comments", body: map[string]any{"body": "On it.", "anchor": anchor}},
		{method: http.MethodPost, path: "issues/" + f.issue + "/asks", body: map[string]any{"question": "Why?", "anchor": anchor}},
		{method: http.MethodPost, path: "artifacts/" + f.projectNotes.ID + "/comments", body: map[string]any{"body": "On it.", "anchor": projectNotes}},
		{method: http.MethodPost, path: "artifacts/" + f.projectNotes.ID + "/asks", body: map[string]any{"question": "Why?", "anchor": projectNotes}},
		{method: http.MethodPatch, path: "asks/" + f.askID, body: map[string]any{"question": "Which one now?"}},
		{method: http.MethodPatch, path: "comments/" + patched, body: map[string]any{"body": "Edited."}},
		{method: http.MethodPut, path: "comments/" + saved + "/body", body: map[string]any{"body": "Saved."}, ifMatch: etag},
		{method: http.MethodDelete, path: "comments/" + deleted},
	} {
		t.Run(row.method+" "+row.path, func(t *testing.T) {
			request := apitest.NewDispatchRequest(t, row.method, "/api/v2/"+row.path, row.body, "alice")
			if row.ifMatch != "" {
				request.Header.Set("If-Match", row.ifMatch)
			}
			response := httptest.NewRecorder()
			f.handler.ServeHTTP(response, request)
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != apicode.InvalidMarkdown.Name() {
				t.Errorf("answered %d %s, want 400 %s", response.Code, response.Body, apicode.InvalidMarkdown.Name())
			}
		})
	}
}
