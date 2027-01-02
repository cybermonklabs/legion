//go:build testhooks

package search_test

import (
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/rerank"
	"github.com/sjawhar/envoy/internal/dispatch/store/searchtest"
)

// TestARerankedPageHoldsAnUploadedTextFile: an uploaded text file that a word of its text finds is
// a hit of a reranked search, and the reranker gets the file's name and the passage of its text
// that holds the word.
func TestARerankedPageHoldsAnUploadedTextFile(t *testing.T) {
	t.Parallel()
	const word, name = "quokkaline", "ledger.txt"
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	issue := testserver.FileIssue(t, handler)
	file, _ := testserver.UploadFileVersion(t, handler, issue, name, "text/plain", []byte("The "+word+" ledger balances.\n"))
	apitest.DrainSearchItems(t, t.Context(), database)

	var sent []rerank.Input
	api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{EverySearch: true, Timeout: time.Minute, Client: keptOrderSentTo(&sent)}
	page := apitest.SearchResponse(t, handler, url.Values{"q": {word}}.Encode())
	if page.RerankFallback != "" || len(sent) == 0 {
		t.Fatalf("a search for %s was not reranked: fallback %q, %d inputs", word, page.RerankFallback, len(sent))
	}
	if !slices.ContainsFunc(page.Results, func(result displaymodel.SearchResult) bool { return result.ID == file }) {
		t.Errorf("a reranked search for %s answers no hit for the file %s: %+v", word, name, page.Results)
	}
	at := slices.IndexFunc(sent, func(input rerank.Input) bool { return input.DocumentName == name })
	if at < 0 {
		t.Fatalf("the reranker got no input of the file %s for a search of %s: %+v", name, word, sent)
	}
	if !strings.Contains(sent[at].Text+" "+sent[at].Passage, word) {
		t.Errorf("the reranker's input of the file %s does not hold %s: %+v", name, word, sent[at])
	}
}

// TestARerankedCommentSendsNothingPastTheBound: a comment whose only word that a search finds
// stands past the first 65,536 characters of its text is a hit of a reranked search, and the
// reranker gets nothing of its text past them.
func TestARerankedCommentSendsNothingPastTheBound(t *testing.T) {
	t.Parallel()
	const near, far = "quokkanote", "marmosetline"
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := testserver.FileIssue(t, handler)
	filler := searchtest.DistinctWords(10_000, "\n\n")
	if len(filler) < 70_000 {
		t.Fatalf("the filler comes to %d bytes, want more than 65,536 characters before the far word", len(filler))
	}
	comment := apitest.SearchComment(t, handler, issue, "alice", "The "+near+" opens the note.\n\n"+filler+"\n\nThe "+far+" closes the note.\n")
	apitest.DrainSearchItems(t, t.Context(), database)

	var sent []rerank.Input
	api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{EverySearch: true, Timeout: time.Minute, Client: keptOrderSentTo(&sent)}
	for _, tc := range []struct {
		word  string
		holds bool
	}{{near, true}, {far, false}} {
		sent = nil
		page := apitest.SearchResponse(t, handler, url.Values{"q": {tc.word}, "kind": {"comment"}}.Encode())
		if page.RerankFallback != "" || len(sent) == 0 {
			t.Fatalf("a search for %s was not reranked: fallback %q, %d inputs", tc.word, page.RerankFallback, len(sent))
		}
		if !slices.ContainsFunc(page.Results, func(result displaymodel.SearchResult) bool { return result.ID == comment }) {
			t.Errorf("a reranked search for %s answers no hit for the comment %s: %+v", tc.word, comment, page.Results)
		}
		at := slices.IndexFunc(sent, func(input rerank.Input) bool { return input.Kind == "comment" })
		if at < 0 {
			t.Errorf("the reranker got no input of the comment for a search of %s: %+v", tc.word, sent)
			continue
		}
		if held := strings.Contains(sent[at].Text+" "+sent[at].Passage, tc.word); held != tc.holds {
			t.Errorf("the reranker's input of the comment holds %s: %v, want %v", tc.word, held, tc.holds)
		}
	}
}
