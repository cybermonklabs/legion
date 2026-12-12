package api

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// mustSearchSnippet is pmdoc.SearchSnippet, failing t where the Markdown engine reads no syntax
// tree of the source.
func mustSearchSnippet(t testing.TB, headline, source, start, stop string, mode pmdoc.DisplayMode) string {
	t.Helper()
	snippet, err := pmdoc.SearchSnippet(headline, source, start, stop, mode)
	if err != nil {
		t.Fatalf("SearchSnippet(%.80q, %.80q): %v", headline, source, err)
	}
	return snippet
}

// A hit whose source the Markdown engine reads no syntax tree of is shown as ts_headline's
// headline as it stands, and the rest of the search answer stands: the scan logs the hit and keeps
// it, rather than failing the search or cutting the source as if it held no code.
func TestASearchHitWhoseSourceTheEngineCannotReadShowsItsHeadline(t *testing.T) {
	// Not parallel: text.UseEngineForTest changes the engine every reader of the process reads by.
	database := storetest.Open(t)
	ctx := context.Background()
	words := strings.Repeat("word ", pmdoc.SearchSnippetWords)
	source := words + "the zqai rig " + words
	var headline string
	if err := database.Pool.QueryRow(ctx,
		`select ts_headline('english', search_text($1), websearch_to_tsquery('english', $2), $3)`,
		source, "zqai", headlineOptionsFor(markStart, markEnd)).Scan(&headline); err != nil {
		t.Fatalf("cut the headline of the source: %v", err)
	}
	if engine, err := mdengine.New(mdengine.Config{}); err == nil {
		engine.Close()
		testcleanup.Add(t, text.UseEngineForTest(engine))
	}
	rows, err := database.Pool.Query(ctx, searchRowShape, headline, source)
	if err != nil {
		t.Fatalf("query the headline row: %v", err)
	}
	defer rows.Close()
	response, err := scanSearchRows(rows, "zqai", 20, 0, false)
	if err != nil {
		t.Fatalf("scan the headline row: %v", err)
	}
	if len(response.Results) != 1 {
		t.Fatalf("scanned %d results, want the one row: %+v", len(response.Results), response.Results)
	}
	if got, want := response.Results[0].Snippet, markSnippet(headline, markStart, markEnd); got != want {
		t.Errorf("the hit's snippet = %q, want its headline as it stands, %q", got, want)
	}
}
