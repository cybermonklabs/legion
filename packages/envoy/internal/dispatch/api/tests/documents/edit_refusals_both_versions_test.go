//go:build testhooks

package documents_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestBothVersionsOfTheEditRouteAnswerTheEditRefusalsAlike(t *testing.T) {
	t.Parallel()
	contract, route := testserver.NewTourContract(t), testserver.TableRoute(t, "POST /api/v2/artifacts/{id}/edits")
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(version, func(t *testing.T) {
			handler, _, _ := testserver.PreconditionTestHandler(t)
			edit := func(artifactID string, body map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				response := apitest.DispatchRequest(t, handler, http.MethodPost, version+"/artifacts/"+artifactID+"/edits", body, "alice")
				if version == "/api/v2" {
					contract.Hold(t, route, response)
				}
				return response
			}
			read := func(artifactID string) documentkit.ArtifactTextForTest {
				t.Helper()
				text := apitest.DecodeBody[documentkit.ArtifactTextForTest](t, apitest.WantStatus(t, "read the document's text",
					apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/text", nil, "alice"), http.StatusOK))
				if text.Token == "" {
					t.Fatalf("the text of %s reads no token: %+v", artifactID, text)
				}
				return text
			}
			refused := func(name, artifactID string, body map[string]any, status int, code string) string {
				t.Helper()
				before := read(artifactID).Markdown
				response := edit(artifactID, body)
				refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, response)
				if response.Code != status || refusal.Code != code {
					t.Fatalf("%s: status=%d body=%s, want %d %s", name, response.Code, response.Body.String(), status, code)
				}
				if after := read(artifactID).Markdown; after != before {
					t.Fatalf("%s: document after the refusal = %q, want %q unchanged", name, after, before)
				}
				return refusal.Error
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
			for _, row := range []struct{ attributes, fault string }{
				{`"large"`, " takes an object, not a string"},
				{`7`, " takes an object, not a number"},
				{`1e999`, " takes an object, not a number"},
				{`true`, " takes an object, not true or false"},
				{`[1]`, " takes an object, not a list"},
				{`[1e999]`, " takes an object, not a list"},
				{`{"size":1e999}`, ".size takes a number in its range"},
			} {
				got := refused("a retype with the attributes "+row.attributes, typed.PrimaryArtifactID, map[string]any{
					"ops": []map[string]any{{"op": "retype", "block": paragraph, "type": "plan_task", "attributes": json.RawMessage(row.attributes)}},
				}, http.StatusBadRequest, "INVALID_JSON")
				if want := "invalid JSON body: ops.0.attributes" + row.fault; got != want {
					t.Errorf("a retype with the attributes %s says %q, want %q", row.attributes, got, want)
				}
			}
			refused("a delete with a number that no float holds", typed.PrimaryArtifactID, map[string]any{
				"ops": []map[string]any{{"op": "delete", "find": "After.", "attributes": json.RawMessage(`{"size":1e999}`)}},
			}, http.StatusBadRequest, "INVALID_JSON")

			list := apitest.CreateInteractionIssue(t, handler, "LIST", "Marker delete guard", "- Parent\n  - Child\n- Other\n")
			artifact := list.PrimaryArtifactID
			before := read(artifact)
			parent := listedBlock(t, handler, artifact, "paragraph", "Parent")
			nested := listedBlock(t, handler, artifact, "bullet_list", "- Child")
			response := edit(artifact, map[string]any{
				"ops":          []map[string]string{{"op": "delete", "find": "- Parent"}},
				"precondition": map[string]any{"blocks": []map[string]string{{"id": parent.ID, "token": parent.Token}}},
			})
			conflict := apitest.DecodeBody[core.EditPreconditionError](t, response)
			if response.Code != http.StatusConflict || conflict.Code != "PRECONDITION_FAILED" || conflict.Current.Document != before.Token || len(conflict.Mismatches) != 0 ||
				!slices.Equal(conflict.UnguardedBlocks, []model.EditBlockPrecondition{{ID: nested.ID, Token: nested.Token}}) ||
				!strings.Contains(conflict.Error, strconv.Quote(nested.ID)) {
				t.Fatalf("a marker delete guarded on the item's paragraph alone: status=%d body=%s, want 409 PRECONDITION_FAILED naming the nested list %s at its token %s",
					response.Code, response.Body.String(), nested.ID, nested.Token)
			}
			if after := read(artifact).Markdown; after != before.Markdown {
				t.Fatalf("document after the refused delete = %q, want %q unchanged", after, before.Markdown)
			}
		})
	}
}
