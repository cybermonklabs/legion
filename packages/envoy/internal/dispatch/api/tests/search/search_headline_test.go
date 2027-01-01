//go:build testhooks

package search_test

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const searchRowShape = `select 1::int, 1::int, 'document'::text, 'issue'::text,
	'SRCH-1'::text, 'Navigation instruments'::text, 'open'::text,
	null::text, null::text, null::text, null::text,
	'spec'::text, 'spec.md'::text, true,
	'0f3b7c1e-8f0a-4a2b-9c6d-2b1f5a7e4c10'::text, null::text, null::text, 0.42::float8, $1::text, $2::text,
	'` + apitest.MarkStart + `'::text, '` + apitest.MarkEnd + `'::text, true,
	1::int, $2::text, null::text[], null::text, null::text, false`

func headlineOptionsFor(start, stop string) string {
	return "StartSel=" + start + ", StopSel=" + stop + ", " + searchkit.HeadlineOptionsForTest
}

func TestSearchScanTakesARowWithANullHeadline(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()

	rows, err := database.Pool.Query(ctx, searchRowShape, nil, nil)
	if err != nil {
		t.Fatalf("query the null-headline row: %v", err)
	}
	defer rows.Close()
	response, err := searchkit.ScanSearchRowsForTest(rows, "astrolabe", 20, 0, true)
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

	marked, err := database.Pool.Query(ctx, searchRowShape, apitest.MarkStart+"astrolabe"+apitest.MarkEnd+" & sextant", "astrolabe & sextant")
	if err != nil {
		t.Fatalf("query the headline row: %v", err)
	}
	defer marked.Close()
	response, err = searchkit.ScanSearchRowsForTest(marked, "astrolabe", 20, 0, false)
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
		source, "CORE-1", headlineOptionsFor(apitest.MarkStart, apitest.MarkEnd)).Scan(&headline); err != nil {
		t.Fatalf("cut the headline: %v", err)
	}
	rows, err := database.Pool.Query(ctx, searchRowShape, headline, source)
	if err != nil {
		t.Fatalf("query the headline row: %v", err)
	}
	defer rows.Close()
	response, err := searchkit.ScanSearchRowsForTest(rows, "CORE-1", 20, 0, true)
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

func TestSearchScanNamesTheTextOfARowThatIsNotWhole(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for missing, change := range map[string][2]string{
		"the rank":                        {`0.42::float8`, `null::float8`},
		"the kind of its owner":           {`'issue'::text`, `null::text`},
		"the key of its issue":            {`'SRCH-1'::text`, `null::text`},
		"the document it stands in":       {`'issue'::text`, `'document'::text`},
		"the name of the document's file": {`'spec.md'::text`, `null::text`},
	} {
		scan := func() (displaymodel.SearchResponse, error) {
			rows, err := database.Pool.Query(t.Context(), strings.Replace(searchRowShape, change[0], change[1], 1), "astrolabe", "astrolabe")
			if err != nil {
				t.Fatalf("query a row without %s: %v", missing, err)
			}
			defer rows.Close()
			return searchkit.ScanSearchRowsForTest(rows, "astrolabe", 20, 0, true)
		}
		if response, err := scan(); err == nil || !strings.Contains(err.Error(), `document "0f3b7c1e-8f0a-4a2b-9c6d-2b1f5a7e4c10"`) {
			t.Errorf("a row without %s answers %+v, %v, want an error that names its text", missing, response.Results, err)
		}
	}
}
