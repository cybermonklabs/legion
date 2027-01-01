//go:build testhooks

package documents_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

type uploadRefusal struct {
	Code    string `json:"code"`
	Error   string `json:"error"`
	Current struct {
		Document string `json:"document"`
	} `json:"current"`
}

// If this test fails because it is brittle, delete it.
func TestUploadRefusalsNameOnlyARemedyTheRouteTakes(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	route := "/api/v2/issues/" + issue.Key + "/artifacts"
	post := func(body map[string]any) (int, uploadRefusal, string) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, route, body, "alice")
		var refusal uploadRefusal
		if response.Code >= http.StatusBadRequest {
			refusal = apitest.DecodeBody[uploadRefusal](t, response)
		}
		return response.Code, refusal, response.Body.String()
	}
	token := func(body map[string]any, document string) map[string]any {
		body["precondition"] = map[string]string{"document": document}
		return body
	}

	created := apitest.DispatchRequest(t, handler, http.MethodPost, route, map[string]any{
		"name": "notes.md", "content": "# Notes\n\nThe first text.\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create notes.md: status=%d body=%s", created.Code, created.Body.String())
	}
	notes := apitest.DecodeBody[apitest.UploadedArtifact](t, created).Artifact.ID
	first := apitest.ReadDocumentPrecondition(t, handler, notes)

	blankRefusal := `"notes.md" names artifact notes-md (notes.md), which exists; a write with no ` +
		`content makes no document and writes no version: edit it with dispatch doc-edit, or give ` +
		`the new document another name`
	blankRefused := func(what string, code int, refusal uploadRefusal, raw string) {
		t.Helper()
		if code != http.StatusBadRequest || refusal.Code != "ARTIFACT_INPUT" || refusal.Error != blankRefusal {
			t.Fatalf("a blank write over notes.md naming %s: status=%d body=%s, want 400 ARTIFACT_INPUT %q",
				what, code, raw, blankRefusal)
		}
		if refusal.Current.Document != "" || strings.Contains(raw, "sha256:") {
			t.Fatalf("a blank write over notes.md naming %s is handed a token: %s", what, raw)
		}
	}
	if code, refusal, raw := post(token(map[string]any{"name": "notes.md", "content": ""}, "")); code != http.StatusBadRequest || refusal.Code != "INVALID_PRECONDITION" {
		t.Fatalf("a blank write over notes.md naming an empty token: status=%d body=%s, want 400 INVALID_PRECONDITION", code, raw)
	}
	for _, c := range []struct {
		name string
		body map[string]any
	}{
		{"no token", map[string]any{"name": "notes.md", "content": ""}},
		{"no content at all", map[string]any{"name": "notes.md"}},
		{"the live token", token(map[string]any{"name": "notes.md", "content": " \n"}, first.Token)},
	} {
		code, refusal, raw := post(c.body)
		blankRefused(c.name, code, refusal, raw)
	}

	secondText := func() map[string]any {
		return map[string]any{"name": "notes.md", "content": "# Notes\n\nA second text.\n"}
	}
	code, refusal, raw := post(secondText())
	if code != http.StatusPreconditionRequired || refusal.Code != "PRECONDITION_REQUIRED" {
		t.Fatalf("content over notes.md naming no token: status=%d body=%s, want 428 PRECONDITION_REQUIRED", code, raw)
	}
	if read := apitest.ReadDocumentPrecondition(t, handler, notes); read.Token != first.Token {
		t.Fatalf("a refused write moved notes.md from %s to %s", first.Token, read.Token)
	}
	if code, _, raw := post(token(secondText(), first.Token)); code != http.StatusCreated {
		t.Fatalf("content over notes.md naming the live token: status=%d body=%s, want 201", code, raw)
	}
	second := apitest.ReadDocumentPrecondition(t, handler, notes)

	code, refusal, raw = post(token(map[string]any{"name": "notes.md", "content": ""}, first.Token))
	blankRefused("a stale token", code, refusal, raw)

	code, refusal, raw = post(token(map[string]any{"name": "notes.md", "content": "# Notes\n\nA third text.\n"}, first.Token))
	if code != http.StatusConflict || refusal.Code != "PRECONDITION_FAILED" || refusal.Current.Document != second.Token {
		t.Fatalf("content over notes.md naming a stale token: status=%d body=%s, want 409 naming %s", code, raw, second.Token)
	}

	if code, _, raw := post(map[string]any{"name": "fresh.md"}); code != http.StatusCreated {
		t.Fatalf("a blank create of fresh.md: status=%d body=%s, want 201", code, raw)
	}
	code, refusal, raw = post(token(map[string]any{"name": "other.md"}, second.Token))
	if code != http.StatusConflict || refusal.Code != "PRECONDITION_FAILED" ||
		!strings.Contains(refusal.Error, "send it again naming no token") {
		t.Fatalf("a blank create of other.md naming a token: status=%d body=%s, want 409 asking for no token", code, raw)
	}
	if code, _, raw := post(map[string]any{"name": "other.md"}); code != http.StatusCreated {
		t.Fatalf("the blank create of other.md sent again naming no token: status=%d body=%s, want 201", code, raw)
	}
}
