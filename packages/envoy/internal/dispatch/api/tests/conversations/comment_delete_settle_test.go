//go:build testhooks

package conversations_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

const insertedWords = "zarquoninserted"

func TestTheLatestVersionsStoresHoldNoWordOfAPendingInsertOnceItsDeleteCommits(t *testing.T) {
	t.Parallel()
	documentService, handler, database := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An insert's words", "The "+insertedWords+" brown fox jumps")
	apitest.WriteBrowserMark(t, database, documentService, issue.PrimaryArtifactID, docs.MarkSpec{
		Kind:  docs.MarkSuggestion,
		ID:    "m-insert",
		Attrs: apitest.BrowserSuggestionAttrs("m-insert", "user:alice", "insert"),
	}, insertedWords+" ")
	specInsert := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body":       "Add this word.",
		"anchor":     map[string]any{"artifact": "spec", "mark_id": "m-insert"},
		"suggestion": map[string]string{"replace_with": insertedWords + " "},
	}, "alice")
	notes := testserver.CreateProjectDocument(t, handler, "TEST", "Design notes", "The "+insertedWords+" brown fox jumps\n")
	apitest.WriteBrowserMark(t, database, documentService, notes.ID, docs.MarkSpec{
		Kind:  docs.MarkSuggestion,
		ID:    "m-notes-insert",
		Attrs: apitest.BrowserSuggestionAttrs("m-notes-insert", "user:alice", "insert"),
	}, insertedWords+" ")
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+notes.ID+"/comments", map[string]any{
		"body":       "Add this word.",
		"anchor":     map[string]any{"artifact": notes.Slug, "mark_id": "m-notes-insert"},
		"suggestion": map[string]string{"replace_with": insertedWords + " "},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("suggest the insert on the project document: status=%d body=%s", created.Code, created.Body.String())
	}
	notesInsert := apitest.DecodeBody[model.Comment](t, created)

	specRef := "dispatch://" + issue.Key + "/spec"
	blocks := apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	if len(blocks) != 1 {
		t.Fatalf("the spec lists the blocks %#v, want its one paragraph", blocks)
	}
	blockRef := specRef + "#b-" + text.EncodeBlockID(blocks[0].ID)
	get := func(target string) func() string {
		return func() string {
			t.Helper()
			return apitest.TreesRequest(t, handler, target, true).Body.String()
		}
	}
	reads := []struct {
		name string
		read func() string
	}{
		{"the block's latest text", get("/api/v2/references?" + url.Values{"to": {blockRef}}.Encode())},
		{"the spec's blocks and their excerpts", get("/api/v2/references?" + url.Values{"to": {specRef}, "kind": {"part_of"}}.Encode())},
		{"the block's name", get(apitest.ReferenceTargetsOf(blockRef))},
		{"search", get("/api/v2/search-results?" + url.Values{"q": {"brown"}}.Encode())},
		{"the related-item check", func() string {
			t.Helper()
			request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2/projects/TEST/related-searches", map[string]any{"title": "brown fox jumps"}, "alice")
			request.Header.Set("Dispatch-Trees", "1")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			apitest.RequireTaken(t, "the related-item check", response, http.StatusOK)
			return response.Body.String()
		}},
	}
	for _, read := range reads {
		if body := read.read(); !strings.Contains(body, insertedWords) {
			t.Fatalf("%s before the deletes gives no %q, so its check after them cannot fail: %s", read.name, insertedWords, body)
		}
	}

	apitest.DeleteThreadComment(t, handler, specInsert.ID, "alice")
	apitest.DeleteThreadComment(t, handler, notesInsert.ID, "alice")
	for _, read := range reads {
		if body := read.read(); strings.Contains(body, insertedWords) {
			t.Errorf("%s straight after the deletes gives the deleted inserts' words %q: %s", read.name, insertedWords, body)
		}
	}
}
