//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestWrittenTextReachesTheDocumentWithLineFeeds(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockAskHandler(t)
	projects := 0
	issue := func(t *testing.T, spec string) (key, artifactID string) {
		t.Helper()
		projects++
		created := apitest.CreateInteractionIssue(t, handler, fmt.Sprintf("LE%c%c", 'A'+projects/26, 'A'+projects%26), "line endings", spec)
		return created.Key, created.PrimaryArtifactID
	}
	ok := func(t *testing.T, response *httptest.ResponseRecorder, what string) {
		t.Helper()
		if response.Code != http.StatusOK && response.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
	}
	const document = "# Title\n\nIntro.\n\nOne\ntwo.\n\n```\na\nb\n```\n"
	entries := []struct {
		name  string
		write func(t *testing.T, eol func(string) string) string
	}{
		{"a spec seeding the document", func(t *testing.T, eol func(string) string) string {
			_, artifactID := issue(t, eol(document))
			return testserver.DocumentMarkdown(t, handler, artifactID)
		}},
		{"an upload making a new document, then a new version", func(t *testing.T, eol func(string) string) string {
			key, _ := issue(t, "Intro.\n")
			var uploaded struct {
				Artifact model.Artifact `json:"artifact"`
			}
			for _, content := range []string{"First.\n", document} {
				response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", map[string]any{
					"name": "notes.md", "content": eol(content),
					"precondition": apitest.UploadBaseNamed(t, handler, "/api/v1/issues/"+key+"/artifacts", "notes.md"),
				}, "alice")
				ok(t, response, "upload")
				uploaded = apitest.DecodeBody[struct {
					Artifact model.Artifact `json:"artifact"`
				}](t, response)
			}
			return testserver.DocumentMarkdown(t, handler, uploaded.Artifact.ID)
		}},
		{"an insert", func(t *testing.T, eol func(string) string) string {
			_, artifactID := issue(t, "Intro.\n")
			ok(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": eol(document)}},
			}, "alice"), "insert")
			return testserver.DocumentMarkdown(t, handler, artifactID)
		}},
		{"a replace in text", func(t *testing.T, eol func(string) string) string {
			_, artifactID := issue(t, "Intro.\n\nBody.\n")
			ok(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "replace", "find": "Body.", "with": eol("One\ntwo.")}},
			}, "alice"), "replace")
			return testserver.DocumentMarkdown(t, handler, artifactID)
		}},
		{"a replace in code", func(t *testing.T, eol func(string) string) string {
			_, artifactID := issue(t, "Intro.\n\n```\nfoo\n```\n")
			ok(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "replace", "find": "foo", "with": eol("a\nb")}},
			}, "alice"), "replace in code")
			return testserver.DocumentMarkdown(t, handler, artifactID)
		}},
		{"an accepted suggestion", func(t *testing.T, eol func(string) string) string {
			key, artifactID := issue(t, "Intro.\n\nBody.\n")
			created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
				"body": "suggest", "anchor": map[string]any{"artifact": "spec", "quote": "Body."},
				"suggestion": map[string]string{"replace_with": eol("One\ntwo.")}, "actor": apitest.SessionActor(),
			})
			ok(t, created, "create suggestion")
			comment := apitest.DecodeBody[model.Comment](t, created)
			ok(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice"), "accept")
			return testserver.DocumentMarkdown(t, handler, artifactID)
		}},
		{"an insert of rows into a table", func(t *testing.T, eol func(string) string) string {
			_, artifactID := issue(t, "| h |\n| :- |\n| old |\n")
			ok(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "insert", "after": "old", "markdown": eol("| a |\n| b |\n")}},
			}, "alice"), "insert rows")
			return testserver.DocumentMarkdown(t, handler, artifactID)
		}},
		{"a retype's attributes", func(t *testing.T, eol func(string) string) string {
			_, artifactID := issue(t, "Question here\n")
			blocks := apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/blocks", nil, "alice"))
			ok(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "retype", "block": blocks[0].ID, "type": "callout", "attributes": map[string]any{"kind": "note", "title": eol("One\ntwo")}}},
			}, "alice"), "retype")
			return strings.ReplaceAll(testserver.DocumentMarkdown(t, handler, artifactID), blocks[0].ID, "block")
		}},
		{"an answer written into its ask block", func(t *testing.T, eol func(string) string) string {
			key, artifactID := issue(t, "Context\n")
			blockID := "decision-" + strings.ToLower(key)
			ok(t, apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
				"actor": apitest.SessionActor(),
				"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": strings.Replace(apitest.TransportAsk, "#decision", "#"+blockID, 1)}},
			}), "write ask block")
			apitest.AwaitIndexedAskBlock(t, handler, artifactID, blockID, "Which transport?")
			ok(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+apitest.BlockAskID(t, handler, key, blockID)+"/answer", map[string]any{
				"selected": []string{"REST"}, "text": eol("REST\nfirst."), "expected_edited_at": nil,
			}, "alice"), "answer")
			markdown := strings.ReplaceAll(testserver.DocumentMarkdown(t, handler, artifactID), blockID, "decision")
			return answeredAt.ReplaceAllString(markdown, `answered_at="…"`)
		}},
		{"a block ask's edited text", func(t *testing.T, eol func(string) string) string {
			key, artifactID := issue(t, "Context\n")
			blockID := "decision-" + strings.ToLower(key)
			ok(t, apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
				"actor": apitest.SessionActor(),
				"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": strings.Replace(apitest.TransportAsk, "#decision", "#"+blockID, 1)}},
			}), "write ask block")
			apitest.AwaitIndexedAskBlock(t, handler, artifactID, blockID, "Which transport?")
			ok(t, apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+apitest.BlockAskID(t, handler, key, blockID), map[string]any{
				"question": eol("Which transport\nships first?\n\nPick one."),
				"options":  []map[string]string{{"label": "REST", "description": eol("Ship\nnow")}, {"label": "gRPC"}},
				"actor":    apitest.SessionActor(),
			}), "edit ask")
			return strings.ReplaceAll(testserver.DocumentMarkdown(t, handler, artifactID), blockID, "decision")
		}},
	}
	for _, entry := range entries {
		t.Run(entry.name, func(t *testing.T) {
			lineFeeds := entry.write(t, func(text string) string { return text })
			for _, ending := range []struct{ name, eol string }{{"CR LF", "\r\n"}, {"a lone carriage return", "\r"}} {
				stored := entry.write(t, func(text string) string { return strings.ReplaceAll(text, "\n", ending.eol) })
				if stored != lineFeeds {
					t.Fatalf("with %s the document stores %q, want %q, what the same text with line feeds stores", ending.name, stored, lineFeeds)
				}
			}
			if strings.Contains(lineFeeds, "\r") {
				t.Fatalf("the document stores a carriage return: %q", lineFeeds)
			}
		})
	}
}

var answeredAt = regexp.MustCompile(`answered_at="[^"]*"`)

func TestAMessageAndACommentBodyAreStoredWithLineFeeds(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockAskHandler(t)
	projects := 0
	issueKey := func(t *testing.T) string {
		t.Helper()
		projects++
		created := apitest.CreateInteractionIssue(t, handler, fmt.Sprintf("MB%c%c", 'A'+projects/26, 'A'+projects%26), "line endings of a body", "Intro.\n")
		return created.Key
	}
	const body = "Lead **bold**\n\n:::a\nbody words\n:::\n\nAfter"
	for _, entry := range []struct {
		name  string
		write func(t *testing.T, sent string) string
	}{
		{"a message's body", func(t *testing.T, sent string) string {
			key := issueKey(t)
			posted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/messages", map[string]any{"body": sent}, "alice")
			if posted.Code != http.StatusCreated {
				t.Fatalf("create message: status=%d body=%s", posted.Code, posted.Body.String())
			}
			rows := testserver.IssueMessageRows(t, handler, key)
			if len(rows) != 1 {
				t.Fatalf("the issue lists %d messages, want the one sent", len(rows))
			}
			return rows[0].Message.Body
		}},
		{"a comment's body", func(t *testing.T, sent string) string {
			key := issueKey(t)
			written := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": sent}, "alice")
			if written.Code != http.StatusCreated {
				t.Fatalf("create comment: status=%d body=%s", written.Code, written.Body.String())
			}
			listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/comments", nil, "alice")
			if listed.Code != http.StatusOK {
				t.Fatalf("list comments: status=%d body=%s", listed.Code, listed.Body.String())
			}
			comments := apitest.DecodeBody[[]model.Comment](t, listed)
			if len(comments) != 1 {
				t.Fatalf("the issue lists %d comments, want the one written", len(comments))
			}
			return comments[0].Body
		}},
		{"an edited comment's body", func(t *testing.T, sent string) string {
			key := issueKey(t)
			written := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Before the edit.\n"}, "alice")
			if written.Code != http.StatusCreated {
				t.Fatalf("create comment: status=%d body=%s", written.Code, written.Body.String())
			}
			created := apitest.DecodeBody[model.Comment](t, written)
			edited := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+created.ID, map[string]any{"body": sent}, "alice")
			if edited.Code != http.StatusOK {
				t.Fatalf("edit comment: status=%d body=%s", edited.Code, edited.Body.String())
			}
			listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/comments", nil, "alice")
			if listed.Code != http.StatusOK {
				t.Fatalf("list comments: status=%d body=%s", listed.Code, listed.Body.String())
			}
			comments := apitest.DecodeBody[[]model.Comment](t, listed)
			if len(comments) != 1 {
				t.Fatalf("the issue lists %d comments, want the one written", len(comments))
			}
			return comments[0].Body
		}},
		{"an edited message's body", func(t *testing.T, sent string) string {
			key := issueKey(t)
			posted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/messages", map[string]any{"body": "Before the edit.\n"}, "alice")
			if posted.Code != http.StatusCreated {
				t.Fatalf("create message: status=%d body=%s", posted.Code, posted.Body.String())
			}
			created := apitest.DecodeBody[model.Message](t, posted)
			edited := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/messages/"+created.ID, map[string]any{"body": sent}, "alice")
			if edited.Code != http.StatusOK {
				t.Fatalf("edit message: status=%d body=%s", edited.Code, edited.Body.String())
			}
			rows := testserver.IssueMessageRows(t, handler, key)
			if len(rows) != 1 {
				t.Fatalf("the issue lists %d messages, want the one sent", len(rows))
			}
			return rows[0].Message.Body
		}},
	} {
		t.Run(entry.name, func(t *testing.T) {
			lineFeeds := entry.write(t, body)
			if lineFeeds != body {
				t.Fatalf("the store holds %q, want the text as it was sent, %q", lineFeeds, body)
			}
			for _, ending := range []struct{ name, eol string }{{"CR LF", "\r\n"}, {"a lone carriage return", "\r"}} {
				stored := entry.write(t, strings.ReplaceAll(body, "\n", ending.eol))
				if stored != lineFeeds {
					t.Fatalf("with %s the store holds %q, want %q, what the same text with line feeds stores", ending.name, stored, lineFeeds)
				}
			}
		})
	}
}
