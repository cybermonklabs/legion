//go:build testhooks

package documents_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files/filestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/filetext"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/searchtest"
)

func searchFileHit(t *testing.T, handler http.Handler, phrase, artifactID string) (displaymodel.SearchResult, bool) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/search?keywords_only=true&q="+url.QueryEscape(phrase), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("search %q: status %d: %s", phrase, response.Code, response.Body.String())
	}
	for _, result := range apitest.DecodeBody[displaymodel.SearchResponse](t, response).Results {
		if result.ID == artifactID {
			return result, true
		}
	}
	return displaymodel.SearchResult{}, false
}

// TestSearchFindsAnUploadedTextFile: an issue's .sql file declared application/x-sql, an issue's
// .jsonl file declared application/octet-stream, and a project's .txt file are each found by a
// phrase of their text, as a document hit: the file's name, a snippet from the file, and the
// artifact's link. A file and a Markdown document holding the same 900 KB of distinct words are
// found, or not, alike by a word near the start, one in the middle and one near the end.
func TestSearchFindsAnUploadedTextFile(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	issue := testserver.FileIssue(t, handler)
	audit, _ := testserver.UploadFileVersion(t, handler, issue, "audit.sql", "application/x-sql",
		[]byte("select key from issues -- whose project label differs from its owner\n"))
	notes, _ := testserver.UploadFileVersion(t, handler, issue, "notes.jsonl", "application/octet-stream",
		[]byte(`{"note":"the quokkaline ledger balances"}`+"\n"))
	uploaded := apitest.MultipartRequest(t, handler, "/api/v2/projects/FILES/artifacts", map[string]string{"name": "report.txt"},
		"report.txt", "text/plain", []byte("The marmoset audit closed with no findings.\n"), "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the project's report.txt: status %d: %s", uploaded.Code, uploaded.Body.String())
	}
	report := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID

	for _, file := range []struct{ name, id, phrase, word string }{
		{"audit.sql", audit, `"whose project label differs from its owner"`, "label"},
		{"notes.jsonl", notes, "quokkaline", "quokkaline"},
		{"report.txt", report, "marmoset", "marmoset"},
	} {
		hit, ok := searchFileHit(t, handler, file.phrase, file.id)
		switch {
		case !ok:
			t.Errorf("a search for %s finds no hit for the file %s", file.phrase, file.name)
		case hit.Kind != "document" || hit.Artifact == nil || hit.Artifact.Name != file.name ||
			!strings.Contains(hit.Snippet, file.word) || !strings.Contains(hit.Href, "/artifacts/") && !strings.Contains(hit.Href, "/documents/"):
			t.Errorf("the hit for the file %s is %+v, want a document hit named %s with a snippet holding %q and the artifact's link", file.name, hit, file.name, file.word)
		}
	}

	body := searchtest.DistinctWords(112_500, " ")
	words := strings.Fields(body)
	if len(body) < 900_000 || len(body) > filetext.TextLimit {
		t.Fatalf("the words come to %d bytes, want 900 KB, within the text search reads of a file", len(body))
	}
	asFile, _ := testserver.UploadFileVersion(t, handler, issue, "words.txt", "text/plain", []byte(body))
	asDocument := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/artifacts", map[string]string{
		"name": "words.md", "content": body,
	}, "alice")
	if asDocument.Code != http.StatusCreated {
		t.Fatalf("upload words.md: status %d: %s", asDocument.Code, asDocument.Body.String())
	}
	document := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, asDocument).Artifact.ID
	for _, word := range []string{words[10], words[len(words)/2], words[len(words)-10]} {
		_, fileFound := searchFileHit(t, handler, word, asFile)
		_, documentFound := searchFileHit(t, handler, word, document)
		if fileFound != documentFound {
			t.Errorf("a search for %s finds the file: %v, and the document of the same text: %v; want the same", word, fileFound, documentFound)
		}
	}
}

// TestSearchFindsAnUploadedTextFileByItsName: a word of an uploaded text file's name that its text
// does not hold finds the file, as a word of a document's name finds the document.
func TestSearchFindsAnUploadedTextFileByItsName(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	issue := testserver.FileIssue(t, handler)
	file, _ := testserver.UploadFileVersion(t, handler, issue, "zephyrine-ledger.txt", "text/plain", []byte("The audit closed with no findings.\n"))
	if _, ok := searchFileHit(t, handler, "zephyrine", file); !ok {
		t.Error("a search for zephyrine, a word of the file's name and not of its text, finds no hit for the file zephyrine-ledger.txt")
	}
}
