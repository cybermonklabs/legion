package api

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// searchFileHit runs a present keyword search for phrase as alice and answers the hit whose id is
// artifactID, and whether there is one.
func searchFileHit(t *testing.T, handler http.Handler, phrase, artifactID string) (displaymodel.SearchResult, bool) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search?keywords_only=true&q="+url.QueryEscape(phrase), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("search %q: status %d: %s", phrase, response.Code, response.Body.String())
	}
	for _, result := range decodeBody[displaymodel.SearchResponse](t, response).Results {
		if result.ID == artifactID {
			return result, true
		}
	}
	return displaymodel.SearchResult{}, false
}

// TestSearchFindsAnUploadedTextFile (INFRA-9261 c-text-found): an issue's .sql file declared
// application/x-sql, an issue's .jsonl file declared application/octet-stream, and a project's
// .txt file are each found by a phrase of their text, as a document hit: the file's name, a
// snippet from the file, and the artifact's link. A file and a Markdown document holding the same
// 900 KB of distinct words are found, or not, alike by a word near the start, one in the middle
// and one near the end.
func TestSearchFindsAnUploadedTextFile(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{files: filestest.NewMemory()})
	issue := fileIssue(t, handler)
	audit, _ := uploadFileVersion(t, handler, issue, "audit.sql", "application/x-sql",
		[]byte("select key from issues -- whose project label differs from its owner\n"))
	notes, _ := uploadFileVersion(t, handler, issue, "notes.jsonl", "application/octet-stream",
		[]byte(`{"note":"the quokkaline ledger balances"}`+"\n"))
	uploaded := multipartRequest(t, handler, "/api/v1/projects/FILES/artifacts", map[string]string{"name": "report.txt"},
		"report.txt", "text/plain", []byte("The marmoset audit closed with no findings.\n"), "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the project's report.txt: status %d: %s", uploaded.Code, uploaded.Body.String())
	}
	report := decodeBody[struct {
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

	// Words of 4 to 7 bytes, most of them 7, cut at the first word past 900 KB, within the 1 MiB
	// search reads of a file.
	var words []string
	size := 0
	for _, word := range strings.Fields(distinctSearchWords(120000)) {
		if size >= 900_000 {
			break
		}
		words = append(words, word)
		size += len(word) + 1
	}
	body := strings.Join(words, " ") + "\n"
	if len(body) < 900_000 {
		t.Fatalf("the words come to %d bytes, want 900 KB", len(body))
	}
	asFile, _ := uploadFileVersion(t, handler, issue, "words.txt", "text/plain", []byte(body))
	asDocument := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]string{
		"name": "words.md", "content": body,
	}, "alice")
	if asDocument.Code != http.StatusCreated {
		t.Fatalf("upload words.md: status %d: %s", asDocument.Code, asDocument.Body.String())
	}
	document := decodeBody[struct {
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

// distinctSearchWords is n words that no stemmer folds together: "zq", one to four letters and
// "x", so 4 to 7 bytes each for n up to 26^4.
func distinctSearchWords(n int) string {
	var text strings.Builder
	for i := range n {
		if i > 0 {
			text.WriteByte(' ')
		}
		text.WriteString("zq")
		for v := i; ; v /= 26 {
			text.WriteByte(byte('a' + v%26))
			if v < 26 {
				break
			}
		}
		text.WriteString("x")
	}
	return text.String()
}
