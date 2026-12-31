//go:build testhooks

package search_test

import (
	"context"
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
// that holds the word. A file whose only such word stands past the first 65,536 characters of its
// text is a hit too, and the reranker gets nothing of its text past them, since a reranked search
// reads no more of a text.
func TestARerankedPageHoldsAnUploadedTextFile(t *testing.T) {
	t.Parallel()
	const near, far = "quokkaline", "marmosetry"
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	issue := testserver.FileIssue(t, handler)
	short, _ := testserver.UploadFileVersion(t, handler, issue, "ledger.txt", "text/plain", []byte("The "+near+" ledger balances.\n"))
	filler := searchtest.DistinctWords(10_000, " ")
	if len(filler) < 70_000 {
		t.Fatalf("the filler comes to %d bytes, want more than 65,536 characters before the far word", len(filler))
	}
	long, _ := testserver.UploadFileVersion(t, handler, issue, "words.txt", "text/plain", []byte(filler+"\n\nThe "+far+" closes the list.\n"))
	apitest.DrainSearchItems(t, t.Context(), database)

	var sent []rerank.Input
	api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{
		EverySearch: true,
		Timeout:     time.Minute,
		Client: rerankForTest(func(_ context.Context, _ string, inputs []rerank.Input) ([]int, error) {
			sent = slices.Clone(inputs)
			order := make([]int, len(inputs))
			for i := range order {
				order[i] = i
			}
			return order, nil
		}),
	}
	for _, tc := range []struct {
		word, id, name string
		holds          bool
	}{
		{near, short, "ledger.txt", true},
		{far, long, "words.txt", false},
	} {
		sent = nil
		page := apitest.SearchResponse(t, handler, url.Values{"q": {tc.word}}.Encode())
		if page.RerankFallback != "" || len(sent) == 0 {
			t.Fatalf("a search for %s was not reranked: fallback %q, %d inputs", tc.word, page.RerankFallback, len(sent))
		}
		found := slices.ContainsFunc(page.Results, func(result displaymodel.SearchResult) bool { return result.ID == tc.id })
		if !found {
			t.Errorf("a reranked search for %s answers no hit for the file %s: %+v", tc.word, tc.name, page.Results)
		}
		at := slices.IndexFunc(sent, func(input rerank.Input) bool { return input.DocumentName == tc.name })
		if at < 0 {
			t.Errorf("the reranker got no input of the file %s for a search of %s: %+v", tc.name, tc.word, sent)
			continue
		}
		if held := strings.Contains(sent[at].Text+" "+sent[at].Passage, tc.word); held != tc.holds {
			t.Errorf("the reranker's input of the file %s holds %s: %v, want %v", tc.name, tc.word, held, tc.holds)
		}
	}
}
