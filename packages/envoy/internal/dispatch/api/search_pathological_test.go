package api

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Ordinary text is searched through search_text: a title, a document, a comment, an ask
// with its answer and a message are each found by a word they hold. A word joined to others by
// underscores is still found by itself, and the snippet marks the match.
func TestSearchFindsOrdinaryAndUnderscoredTextAfterSearchText(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{settle: pastTheRun})
	corpus := seedSearchCorpus(t, handler)
	// All writes finish before the independent searches run.
	message := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+corpus.issueKey+"/messages", map[string]any{
		"body": "set LEGION_E2E_MODEL_GATEWAY_URL and the pod_safety_overlay_name_for_each_role_in_the_bundle_of_prompts_the_daemon_snapshots_at_boot_time first",
	}, "alice")
	if message.Code != http.StatusCreated {
		t.Fatalf("create underscored message: status=%d body=%s", message.Code, message.Body.String())
	}
	messageID := decodeBody[model.Message](t, message).ID
	for _, test := range []struct {
		query, kind, id string
		marked          bool
	}{
		{"astrolabe", "document", corpus.primaryArtifactID, false},
		{"sextant", "comment", corpus.commentID, false},
		{"alidade", "ask", corpus.askID, false},
		{"compass calibration", "message", corpus.messageID, false},
		{"navigation instruments", "issue", corpus.issueKey, false},
		{"legion_e2e_model_gateway_url", "message", messageID, true},
		{"gateway", "message", messageID, true},
		{"snapshots", "message", messageID, true},
		{"boot", "message", messageID, true},
	} {
		t.Run(test.query, func(t *testing.T) {
			t.Parallel()
			results := searchResponse(t, handler, "q="+url.QueryEscape(test.query)).Results
			for _, result := range results {
				if result.Kind == test.kind && result.ID == test.id && (!test.marked || strings.Contains(result.Snippet, "<mark>")) {
					return
				}
			}
			t.Errorf("search %q: no %s %s (marked snippet required: %t) among %d results", test.query, test.kind, test.id, test.marked, len(results))
		})
	}
}

// Each pair of `)_` repetitions makes an emphasis node and two text nodes. Use just over
// the limit, with an extra pair so the input remains over it at either end of a line.
func markdownPastElementLimit() string {
	return strings.Repeat(")_", 2*(pmdoc.MaxDocumentElements/3+2))
}

// A document whose markdown makes more elements than one write may hold is refused as too large
// to store on a new document (SeedText) and on a replacement (ReplaceText), never a 500.
func TestUploadRefusesADocumentTooLargeToStore(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{settle: pastTheRun})
	issue := createArtifactIssue(t, handler)
	body := []byte(markdownPastElementLimit())
	owner := "/api/v1/issues/" + issue.Key + "/artifacts"
	t.Run("new document", func(t *testing.T) {
		t.Parallel()
		response := multipartRequest(t, handler, owner, map[string]string{"name": "too-large.md"}, "body.md", "text/markdown", body, "alice")
		if !refusedTooLarge(t, response) {
			t.Fatalf("seed of a document too large to store: status=%d body=%.400s, want 413 CAP_EXCEEDED", response.Code, response.Body.String())
		}
		if listing := dispatchRequest(t, handler, http.MethodGet, owner, nil, "alice"); strings.Contains(listing.Body.String(), "too-large") {
			t.Fatalf("the refused seed left an artifact behind: %.300s", listing.Body.String())
		}
	})
	t.Run("replacement", func(t *testing.T) {
		t.Parallel()
		if first := multipartRequest(t, handler, owner, map[string]string{"name": "notes.md"}, "body.md", "text/markdown", []byte("# Notes\n"), "alice"); first.Code != http.StatusCreated {
			t.Fatalf("seed notes.md: status=%d body=%.300s", first.Code, first.Body.String())
		}
		response := multipartRequest(t, handler, owner, map[string]string{"name": "notes.md", "precondition": encodeUploadBase(t, uploadBaseNamed(t, handler, owner, "notes.md"))}, "body.md", "text/markdown", body, "alice")
		if !refusedTooLarge(t, response) {
			t.Fatalf("replacement by a document too large to store: status=%d body=%.400s, want 413 CAP_EXCEEDED", response.Code, response.Body.String())
		}
		text := dispatchRequest(t, handler, http.MethodGet, owner+"/notes-md/text", nil, "alice")
		if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), `"markdown":"# Notes\n"`) {
			t.Fatalf("notes.md after the refused replacement: status=%d body=%.300s, want its first version", text.Code, text.Body.String())
		}
	})
}

// Every route that writes a caller's markdown refuses markdown past the element limit as 413
// CAP_EXCEEDED, and writes nothing: a spec at issue creation, an issue's and a project's document
// upload as JSON, and an edit's insert and replace.
func TestEveryMarkdownWriteRefusesMarkdownPastTheElementLimit(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{settle: pastTheRun})
	issue := createInteractionIssue(t, handler, "TEST", "Element limit", "Before.\n")
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "DOCS", "name": "Docs"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	heavy := markdownPastElementLimit()
	refuse := func(t *testing.T, path string, body any) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, path, body, "alice")
		if response.Code != http.StatusRequestEntityTooLarge || !strings.Contains(response.Body.String(), `"code":"CAP_EXCEEDED"`) {
			t.Errorf("status=%d body=%.300s, want 413 CAP_EXCEEDED", response.Code, response.Body.String())
		}
	}
	t.Run("a spec at issue creation", func(t *testing.T) {
		t.Parallel()
		refuse(t, "/api/v1/issues", map[string]string{"project": "TEST", "title": "Too heavy", "spec": heavy})
		if listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST", nil, "alice"); strings.Contains(listed.Body.String(), "Too heavy") {
			t.Errorf("the refused issue was created: %.300s", listed.Body.String())
		}
	})
	for _, upload := range []struct{ name, path string }{
		{"an issue's document upload", "/api/v1/issues/" + issue.Key + "/artifacts"},
		{"a project's document upload", "/api/v1/projects/DOCS/artifacts"},
	} {
		t.Run(upload.name, func(t *testing.T) {
			t.Parallel()
			refuse(t, upload.path, map[string]string{"name": "heavy.md", "content": heavy})
			if listed := dispatchRequest(t, handler, http.MethodGet, upload.path, nil, "alice"); strings.Contains(listed.Body.String(), "heavy") {
				t.Errorf("a refused upload left a document behind: %.300s", listed.Body.String())
			}
		})
	}
	// Edits share a document. Keep them sequential so each verdict reads its own result.
	for _, edit := range []struct {
		name string
		op   map[string]string
	}{
		{"an edit's insert", map[string]string{"op": "insert", "after": "end", "markdown": heavy}},
		{"an edit's replace", map[string]string{"op": "replace", "find": "Before.", "with": heavy}},
	} {
		t.Run(edit.name, func(t *testing.T) {
			refuse(t, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{"ops": []map[string]string{edit.op}})
			if text := documentMarkdown(t, handler, issue.PrimaryArtifactID); text != "Before.\n" {
				t.Errorf("the spec after the refused edit = %.300q, want it unchanged", text)
			}
		})
	}
}
