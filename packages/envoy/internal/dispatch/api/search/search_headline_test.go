package search_test

import (
	"context"
	searchroutes "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"strings"
	"testing"
)

func TestSearchScanTakesARowWithANullHeadline(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()

	rows, err := database.Pool.Query(ctx, searchtest.RowShape, nil, nil)
	if err != nil {
		t.Fatalf("query the null-headline row: %v", err)
	}
	defer rows.Close()
	response, err := searchroutes.ScanRows(rows, "astrolabe", 20, 0, true)
	if err != nil {
		t.Fatalf("scan the null-headline row: %v", err)
	}
	if len(response.Results) != 1 {
		t.Fatalf("scanned %d results, want the one row: %+v", len(response.Results), response.Results)
	}
	if got := response.Results[0].Snippet; got != "" {
		t.Errorf("the null headline became the snippet %q, want none", got)
	}
	if got := response.Results[0].SnippetTree; len(got) != 0 {
		t.Errorf("the null headline became the snippet tree %s, want none", got)
	}
	if got := response.Results[0].Href; got == "" {
		t.Errorf("the row with no headline lost its href: %+v", response.Results[0])
	}

	marked, err := database.Pool.Query(ctx, searchtest.RowShape, searchtest.MarkStart+"astrolabe"+searchtest.MarkEnd+" & sextant", "astrolabe & sextant")
	if err != nil {
		t.Fatalf("query the headline row: %v", err)
	}
	defer marked.Close()
	response, err = searchroutes.ScanRows(marked, "astrolabe", 20, 0, false)
	if err != nil {
		t.Fatalf("scan the headline row: %v", err)
	}
	if len(response.Results) != 1 {
		t.Fatalf("scanned %d results, want the one row: %+v", len(response.Results), response.Results)
	}
	if got, want := response.Results[0].Snippet, "<mark>astrolabe</mark> &amp; sextant"; got != want {
		t.Errorf("the headline became the snippet %q, want %q", got, want)
	}
}

func TestSearchScanReadsTheSnippetOutOfTheTextTheHeadlineWasCutFrom(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const source = "Run `CORE-1` locally please"
	var headline string
	if err := database.Pool.QueryRow(ctx,
		`select ts_headline('english', search_text($1), websearch_to_tsquery('english', $2), $3)`,
		source, "CORE-1", searchtest.HeadlineOptionsFor(searchtest.MarkStart, searchtest.MarkEnd)).Scan(&headline); err != nil {
		t.Fatalf("cut the headline: %v", err)
	}
	rows, err := database.Pool.Query(ctx, searchtest.RowShape, headline, source)
	if err != nil {
		t.Fatalf("query the headline row: %v", err)
	}
	defer rows.Close()
	response, err := searchroutes.ScanRows(rows, "CORE-1", 20, 0, true)
	if err != nil {
		t.Fatalf("scan the headline row: %v", err)
	}
	if len(response.Results) != 1 {
		t.Fatalf("scanned %d results, want the one row: %+v", len(response.Results), response.Results)
	}
	result := response.Results[0]
	if want := "Run `<mark>CORE</mark><mark>-1</mark>` locally please"; result.Snippet != want {
		t.Errorf("the headline %q became the snippet %q, want %q", headline, result.Snippet, want)
	}
	if !strings.Contains(string(result.SnippetTree), `"inlineCode"`) {
		t.Errorf("the snippet tree holds no code span: %s", result.SnippetTree)
	}
}
