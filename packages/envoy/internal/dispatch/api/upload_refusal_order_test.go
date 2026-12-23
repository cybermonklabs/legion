package api

import (
	"net/http"
	"strings"
	"testing"
)

type uploadRefusal struct {
	Code    string `json:"code"`
	Error   string `json:"error"`
	Current struct {
		Document string `json:"document"`
	} `json:"current"`
}

// An upload route has two refusals that one write can meet: a write with no content over a
// document that exists (400 ARTIFACT_INPUT, blankWriteToADocumentThatExists) and a replacement
// naming a token the document has moved past (409 PRECONDITION_FAILED). A blank write over a held
// name is refused whatever token it names, so telling its writer to name one would send them into
// a second refusal. A precondition that is not well formed is answered as malformed first; past
// that, the blank refusal stands ahead of every check of the token against the document, and each
// refusal names only a remedy this route then takes. A replacement with content that names no
// token is taken, as it was before #3000, until every deployed client sends one (INFRA-4980).
// Each case drives its refusal, and then the remedy the refusal names, to its answer.
// If this test fails because it is brittle, delete it.
func TestUploadRefusalsNameOnlyARemedyTheRouteTakes(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	route := "/api/v1/issues/" + issue.Key + "/artifacts"
	post := func(body map[string]any) (int, uploadRefusal, string) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, route, body, "alice")
		var refusal uploadRefusal
		if response.Code >= http.StatusBadRequest {
			refusal = decodeBody[uploadRefusal](t, response)
		}
		return response.Code, refusal, response.Body.String()
	}
	token := func(body map[string]any, document string) map[string]any {
		body["precondition"] = map[string]string{"document": document}
		return body
	}

	created := dispatchRequest(t, handler, http.MethodPost, route, map[string]any{
		"name": "notes.md", "content": "# Notes\n\nThe first text.\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create notes.md: status=%d body=%s", created.Code, created.Body.String())
	}
	notes := decodeBody[uploadedArtifact](t, created).Artifact.ID
	first := readDocumentPrecondition(t, handler, notes)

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

	if code, _, raw := post(map[string]any{"name": "notes.md", "content": "# Notes\n\nA second text.\n"}); code != http.StatusCreated {
		t.Fatalf("content over notes.md naming no token: status=%d body=%s, want 201", code, raw)
	}
	second := readDocumentPrecondition(t, handler, notes)
	if second.Token == first.Token {
		t.Fatalf("the replacement naming no token left notes.md at %s", first.Token)
	}

	code, refusal, raw := post(token(map[string]any{"name": "notes.md", "content": ""}, first.Token))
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
