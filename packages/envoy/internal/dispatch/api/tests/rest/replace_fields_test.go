//go:build testhooks

package rest_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// If this test fails because it is brittle, delete it.
func TestAReplaceWithoutItsWithIsRefused(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Replace fields", "Intro.\n\nPlanning notes here.\n\nOutro.\n")
	before, versions := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID), len(apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID))
	for index, test := range []struct {
		name  string
		op    map[string]any
		wants []string
	}{
		{
			name:  "a replace with no with",
			op:    map[string]any{"op": "replace", "find": "Planning notes here."},
			wants: []string{"operation 1: replace names no with"},
		},
		{
			name:  "a replace whose with is null",
			op:    map[string]any{"op": "replace", "find": "Planning notes here.", "with": nil},
			wants: []string{"operation 1: replace names no with"},
		},
		{
			name:  "a replace carrying a field replace does not take",
			op:    map[string]any{"op": "replace", "find": "Planning notes here.", "with": "Plan.", "after": "Intro."},
			wants: []string{"operation 1: replace carries after, which replace does not take"},
		},
		{
			name:  "a replace carrying markdown in place of with",
			op:    map[string]any{"op": "replace", "find": "Planning notes here.", "markdown": "Plan."},
			wants: []string{"operation 1: replace names no with", "carries markdown, which replace does not take"},
		},
		{
			name:  "a replace carrying a member no operation takes beside its with",
			op:    map[string]any{"op": "replace", "find": "Planning notes here.", "with": "Plan.", "replacement": "Other."},
			wants: []string{"operation 1: replace carries replacement, which replace does not take"},
		},
		{
			name:  "a replace carrying an empty markdown beside its with",
			op:    map[string]any{"op": "replace", "find": "Planning notes here.", "with": "Plan.", "markdown": ""},
			wants: []string{"operation 1: replace carries markdown, which replace does not take"},
		},
		{
			name:  "a replace carrying its new text as text",
			op:    map[string]any{"op": "replace", "find": "Planning notes here.", "text": "Plan."},
			wants: []string{"operation 1: replace names no with", "carries text, which replace does not take"},
		},
	} {
		apis := []string{"/api/v1"}
		if index == 0 {
			apis = append(apis, "/api/v2")
		}
		for _, version := range apis {
			t.Run(version+": "+test.name, func(t *testing.T) {
				response := apitest.SessionRequest(t, handler, http.MethodPost, version+"/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
					"ops":   []map[string]any{{"op": "replace", "find": "Intro.", "with": "Opening."}, test.op},
					"actor": apitest.SessionActor(),
				})
				body := apitest.DecodeBody[struct {
					Code  string `json:"code"`
					Error string `json:"error"`
				}](t, response)
				if response.Code != http.StatusBadRequest || body.Code != "REPLACE_FIELDS" {
					t.Fatalf("replace %v: status=%d code=%q error=%q, want 400 REPLACE_FIELDS", test.op, response.Code, body.Code, body.Error)
				}
				for _, want := range test.wants {
					if !strings.Contains(body.Error, want) {
						t.Fatalf("refusal = %q, want it to say %q", body.Error, want)
					}
				}
				if after := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); after != before {
					t.Fatalf("document after the refused batch = %q, want %q unchanged", after, before)
				}
				if after := len(apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID)); after != versions {
					t.Fatalf("versions after the refused batch = %d, want %d", after, versions)
				}
			})
		}
	}
}

func TestAReplaceWithAnEmptyWithDeletesItsMatch(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Empty with", "Intro.\n\nPlanning notes here.\n\nOutro.\n")
	response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops":   []map[string]any{{"op": "replace", "find": " notes", "with": ""}},
		"actor": apitest.SessionActor(),
	})
	if response.Code != http.StatusOK {
		t.Fatalf("replace with an empty with: status=%d body=%s", response.Code, response.Body.String())
	}
	if after, want := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID), "Intro.\n\nPlanning here.\n\nOutro.\n"; after != want {
		t.Fatalf("document after the replace = %q, want %q", after, want)
	}
}

func TestAnUnauthenticatedReplaceCarryingAForeignMemberIsRefusedForItsIdentity(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "No identity", "Intro.\n\nPlanning notes here.\n\nOutro.\n")
	before := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "replace", "find": "Planning notes here.", "with": "Plan.", "replacement": "Other."}},
	}, "")
	if response.Code != http.StatusUnauthorized || !strings.Contains(response.Body.String(), `"code":"NO_IDENTITY"`) {
		t.Fatalf("unauthenticated replace carrying replacement: status=%d body=%s, want 401 NO_IDENTITY", response.Code, response.Body.String())
	}
	if after := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); after != before {
		t.Fatalf("document after the refused edit = %q, want %q unchanged", after, before)
	}
}

func TestAnEditBodyWithBytesAfterItsValueIsRefused(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "One value", "Intro.\n\nPlanning notes here.\n\nOutro.\n")
	before := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
	body := `{"ops":[{"op":"replace","find":" notes","with":""}],"actor":{"kind":"session","id":"session-0123456789abcdef"}}]`
	request := httptest.NewRequest(http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_JSON"`) {
		t.Fatalf("edit whose body goes on after its value: status=%d body=%s, want 400 INVALID_JSON", response.Code, response.Body.String())
	}
	if after := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); after != before {
		t.Fatalf("document after the refused edit = %q, want %q unchanged", after, before)
	}
}
