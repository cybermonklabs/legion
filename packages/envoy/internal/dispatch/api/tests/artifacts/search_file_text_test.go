//go:build testhooks

package artifacts_test

import (
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/filetext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/searchtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
// artifact's link. A file and a Markdown document holding the same 60 KB of distinct words are each
// found by a word near the start, one in the middle and one near the end.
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

	body := searchtest.DistinctWords(7_500, " ")
	words := strings.Fields(body)
	if len(body) < 60_000 || len(body) > filetext.SearchLimit {
		t.Fatalf("the words come to %d bytes, want 60 KB, within the text search reads of a file", len(body))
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
		if !fileFound || !documentFound {
			t.Errorf("a search for %s finds the file: %v, and the document of the same text: %v; want both", word, fileFound, documentFound)
		}
	}
}

// TestSearchReadsTheFirst64KiBOfAnUploadedFile: of a file of 100 KB a search finds a word at its start
// and not one at 90 KB, takes the snippet of a hit by the file's name from the first 64 KiB, and does
// not put the file first for a whole number that its first 64 KiB hold in a link address alone. The
// answer says how far files are read, an empty one too, and so does the hit in the longer file and not
// the one in a file of 10 KB. A search that reads no file says nothing: of comments alone, for an issue
// key, at a past time, and of a server that lets no file into its search.
func TestSearchReadsTheFirst64KiBOfAnUploadedFile(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, Files: filestest.NewMemory()})
	issue := testserver.FileIssue(t, handler)
	const number = "47011001522"
	link := "See https://ci.example.org?run=" + number + " for the run of the night.\n"
	padding := func(bytes int) string { return strings.Repeat("a line of padding\n", bytes/18) }
	long, _ := testserver.UploadFileVersion(t, handler, issue, "wolframite-count.log", "text/plain",
		[]byte("The quokkaline ledger opens.\n"+link+padding(90_000)+"The numbatite and wolframite count is "+number+".\n"+padding(10_000)))
	short, _ := testserver.UploadFileVersion(t, handler, issue, "short.log", "text/plain",
		[]byte("The quokkaline ledger closes.\n"+link+padding(10_000)))
	search := func(handler http.Handler, query string) displaymodel.SearchResponse {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/search?keywords_only=true&"+query, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("search %s: status %d: %s", query, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[displaymodel.SearchResponse](t, response)
	}

	opened := search(handler, "q=quokkaline")
	marks := map[string]int{}
	for _, hit := range opened.Results {
		marks[hit.ID] = hit.FileBytesSearched
	}
	if want := map[string]int{long: 65536, short: 0}; opened.FileBytesSearched != 65536 || !maps.Equal(marks, want) {
		t.Errorf("a search for a word at the start of both files answers file_bytes_searched %d, and by hit %v; want 65536 and %v", opened.FileBytesSearched, marks, want)
	}
	if behind := search(handler, "q=numbatite"); len(behind.Results) != 0 || behind.FileBytesSearched != 65536 {
		t.Errorf("a search for a word at 90 KB answers %+v with file_bytes_searched %d, want no hit and 65536", behind.Results, behind.FileBytesSearched)
	}
	if named, ok := searchFileHit(t, handler, "wolframite", long); !ok || !strings.Contains(named.Snippet, "quokkaline") || strings.Contains(named.Snippet, "numbatite") {
		t.Errorf("the hit by the longer file's name (there: %v) has the snippet %q, want one from the file's start", ok, named.Snippet)
	}
	var order []string
	for _, hit := range search(handler, "q="+number).Results {
		order = append(order, hit.ID)
	}
	if want := []string{short, long}; !slices.Equal(order, want) {
		t.Errorf("a search for a number in a link address of both files, and in the text of the longer one at 90 KB, answers %v, want the shorter file first, %v", order, want)
	}
	current := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/search-results?keywords_only=true&q=quokkaline", nil, "alice")
	if answer := apitest.DecodeBody[struct {
		FileBytesSearched int `json:"file_bytes_searched"`
	}](t, current); current.Code != http.StatusOK || answer.FileBytesSearched != 65536 {
		t.Errorf("GET /api/v2/search-results: status %d, file_bytes_searched %d, want 200 and 65536", current.Code, answer.FileBytesSearched)
	}

	cut := apitest.DatabaseCut(t, database)
	apitest.FillTextVersionsPast(t, database, cut)
	later := storetest.SecondProcess(t, database)
	later.FileSearch = store.FileSearchOff
	off, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: later})
	for what, answer := range map[string]displaymodel.SearchResponse{
		"of comments alone":                  search(handler, "q=quokkaline&kind=comment"),
		"for an issue key":                   search(handler, "q="+issue),
		"at a past time":                     search(handler, "q=quokkaline&as_of="+url.QueryEscape(cut.String())),
		"of a server that searches no files": search(off, "q=quokkaline"),
	} {
		if answer.FileBytesSearched != 0 {
			t.Errorf("a search %s answers file_bytes_searched %d, want none", what, answer.FileBytesSearched)
		}
		for _, hit := range answer.Results {
			if hit.FileBytesSearched != 0 {
				t.Errorf("a search %s answers file_bytes_searched %d at the hit %s, want none", what, hit.FileBytesSearched, hit.ID)
			}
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
