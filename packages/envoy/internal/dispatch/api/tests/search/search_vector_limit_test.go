//go:build testhooks

package search_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/searchtest"
)

func TestADocumentPastTheSearchVectorLimitVersionsAndIsFound(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateArtifactIssue(t, handler)
	// A vector holds each word of 100 bytes in 104, so these pass its limit in a text under the
	// limit of a document.
	word := func(n int) string { return fmt.Sprintf("w%099d", n) }
	var text strings.Builder
	for n := range 10_200 {
		text.WriteString(word(n))
		if n%100 == 99 {
			text.WriteString("\n\n")
		} else {
			text.WriteString(" ")
		}
	}
	markdown := text.String()
	var refused *pgconn.PgError
	if _, err := database.Pool.Exec(t.Context(), "select to_tsvector('english', $1::text)", markdown); !errors.As(err, &refused) || refused.Code != pgerrcode.ProgramLimitExceeded {
		t.Fatalf("the vector of the words answers %v, want the refusal %s: the text must pass the limit of a vector", err, pgerrcode.ProgramLimitExceeded)
	}

	before := len(apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID))
	edited := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": markdown}},
	}, "alice")
	if edited.Code != http.StatusOK {
		t.Fatalf("insert the words: status=%d body=%.300s", edited.Code, edited.Body.String())
	}
	if after := len(apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID)); after != before+1 {
		t.Fatalf("the edit left %d versions, want %d", after, before+1)
	}

	uploaded := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "distinct-words.md",
	}, "body.md", "text/markdown", []byte(markdown), "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the words: status=%d body=%.300s", uploaded.Code, uploaded.Body.String())
	}
	upload := apitest.DecodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, uploaded)

	found := map[string]bool{}
	for _, result := range apitest.SearchResponse(t, handler, "q="+word(1)).Results {
		if result.Kind == "document" {
			found[result.ID] = true
		}
	}
	for name, id := range map[string]string{"the edited spec": issue.PrimaryArtifactID, "the upload": upload.Artifact.ID} {
		if !found[id] {
			t.Errorf("search for the first word did not find %s (%s)", name, id)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAnIssueTitlePastTheSearchVectorLimitIsRefused(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "WORDS", "name": "Words"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	first := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "WORDS", "title": "w000001"}, "alice")
	if first.Code != http.StatusCreated {
		t.Fatalf("create an issue titled w000001: status=%d body=%.300s", first.Code, first.Body.String())
	}
	word := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, first).Key

	title := strings.TrimSpace(searchtest.DistinctWords(100_000, " "))
	want := fmt.Sprintf("title is %d characters over the %d-character limit (%d/%d)",
		len(title)-contracts.IssueTitleMax, contracts.IssueTitleMax, len(title), contracts.IssueTitleMax)
	refused := func(what string, response *httptest.ResponseRecorder) {
		t.Helper()
		body := response.Body.String()
		refusal := apitest.DecodeBody[struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}](t, response)
		if response.Code != http.StatusBadRequest || refusal.Code != "CAP_EXCEEDED" || refusal.Error != want {
			t.Fatalf("%s: status=%d body=%.300s, want 400 CAP_EXCEEDED %q", what, response.Code, body, want)
		}
	}
	for _, force := range []bool{false, true} {
		refused(fmt.Sprintf("create the long title, force %t", force), apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "WORDS", "title": title, "force": force,
		}, "alice"))
	}
	refused("retitle "+word+" to the long title", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+word, map[string]any{"title": title}, "alice"))

	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=WORDS", nil, "alice")
	issues := apitest.DecodeBody[[]struct {
		Key   string `json:"key"`
		Title string `json:"title"`
	}](t, listed)
	if len(issues) != 1 || issues[0].Key != word || issues[0].Title != "w000001" {
		t.Fatalf("WORDS holds %+v, want only %s titled w000001", issues, word)
	}
}
