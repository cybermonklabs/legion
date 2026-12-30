//go:build testhooks

package documents_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestBothVersionsOfTheEditRouteAnswerTheEditRefusalsAlike(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(version, func(t *testing.T) {
			handler, _, _ := testserver.PreconditionTestHandler(t)
			edit := func(artifactID string, body map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				return apitest.DispatchRequest(t, handler, http.MethodPost, version+"/artifacts/"+artifactID+"/edits", body, "alice")
			}
			refused := func(name, artifactID string, body map[string]any, status int, code string) {
				t.Helper()
				before := apitest.ReadDocumentPrecondition(t, handler, artifactID).Markdown
				response := edit(artifactID, body)
				if got := apitest.DecodeBody[struct {
					Code string `json:"code"`
				}](t, response).Code; response.Code != status || got != code {
					t.Fatalf("%s: status=%d body=%s, want %d %s", name, response.Code, response.Body.String(), status, code)
				}
				if after := apitest.ReadDocumentPrecondition(t, handler, artifactID).Markdown; after != before {
					t.Fatalf("%s: document after the refusal = %q, want %q unchanged", name, after, before)
				}
			}

			link := apitest.CreateInteractionIssue(t, handler, "LINK", "Link edge", "Sami wrote [this](https://example.com/Sami) today.\n")
			refused("a find across a link's edge", link.PrimaryArtifactID, map[string]any{
				"ops": []map[string]any{{"op": "replace", "find": "wrote this", "with": "wrote that"}},
			}, http.StatusBadRequest, "FIND_CROSSES_SPAN")

			typed := apitest.CreateInteractionIssue(t, handler, "TYPED", "Typed insert", apitest.TypedInsertSpec)
			paragraph := testserver.ParagraphIDOf(t, handler, typed.PrimaryArtifactID, "The read succeeds.")
			refused("a heading inserted in a requirement", typed.PrimaryArtifactID, map[string]any{
				"ops": []map[string]any{{"op": "insert", "after": "block:" + paragraph, "markdown": "## Latency"}},
			}, http.StatusBadRequest, "INSERT_DOES_NOT_FIT")
			pastFloat := json.RawMessage(`{"size":1e999}`)
			refused("a retype with a number that no float holds", typed.PrimaryArtifactID, map[string]any{
				"ops": []map[string]any{{"op": "retype", "block": paragraph, "type": "plan_task", "attributes": pastFloat}},
			}, http.StatusBadRequest, "INVALID_JSON")
			refused("a delete with a number that no float holds", typed.PrimaryArtifactID, map[string]any{
				"ops": []map[string]any{{"op": "delete", "find": "After.", "attributes": pastFloat}},
			}, http.StatusBadRequest, "INVALID_JSON")
			noObject := edit(typed.PrimaryArtifactID, map[string]any{
				"ops": []map[string]any{{"op": "retype", "block": paragraph, "type": "plan_task", "attributes": "large"}},
			})
			if message := apitest.DecodeBody[struct {
				Error string `json:"error"`
			}](t, noObject).Error; noObject.Code != http.StatusBadRequest || !strings.HasSuffix(message, "of type map[string]interface {}") {
				t.Fatalf("a retype whose attributes are no object: status=%d body=%s, want 400 naming the type map[string]interface {}", noObject.Code, noObject.Body.String())
			}

			list := apitest.CreateInteractionIssue(t, handler, "LIST", "Marker delete guard", "- Parent\n  - Child\n- Other\n")
			artifact := list.PrimaryArtifactID
			before := apitest.ReadDocumentPrecondition(t, handler, artifact)
			parent := listedBlock(t, handler, artifact, "paragraph", "Parent")
			nested := listedBlock(t, handler, artifact, "bullet_list", "- Child")
			response := edit(artifact, map[string]any{
				"ops":          []map[string]string{{"op": "delete", "find": "- Parent"}},
				"precondition": map[string]any{"blocks": []map[string]string{{"id": parent.ID, "token": parent.Token}}},
			})
			if !refusedUnguarded(t, response, before.Token, nested) {
				t.Fatalf("a marker delete guarded on the item's paragraph alone: status=%d body=%s, want 409 PRECONDITION_FAILED naming the nested list %s at its token %s",
					response.Code, response.Body.String(), nested.ID, nested.Token)
			}
			if after := apitest.ReadDocumentPrecondition(t, handler, artifact).Markdown; after != before.Markdown {
				t.Fatalf("document after the refused delete = %q, want %q unchanged", after, before.Markdown)
			}
		})
	}
}
