//go:build testhooks

package search_test

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func TestNamedIssueLeadsSearchUnlessExcluded(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "KEYS", "Navigation instruments", "")
	citing := apitest.CreateSearchIssue(t, w.handler, "KEYS", w.issue+" tide gauge survey", "")
	cut := w.Cut(t)
	w.Fill(t, cut)

	for _, asOf := range []string{"", cut.String()} {
		query := url.Values{"q": {"tide gauge survey " + strings.ToLower(w.issue)}, "keywords_only": {"true"}}
		if asOf != "" {
			query.Set(core.AsOfParameterForTest, asOf)
		}
		got := apitest.SearchResponse(t, w.handler, query.Encode())
		if len(got.Results) < 2 || got.Results[0].ID != w.issue || got.Results[0].Rank < searchkit.SearchOwnKeyLeadForTest || apitest.SearchResultOf(got, "issue", citing) == nil {
			t.Fatalf("as_of=%q: named issue %s must lead and citing issue %s must also be found, got %+v", asOf, w.issue, citing, got.Results)
		}
		query.Set("q", w.issue+" -navigation")
		got = apitest.SearchResponse(t, w.handler, query.Encode())
		if apitest.SearchResultOf(got, "issue", w.issue) != nil || apitest.SearchResultOf(got, "issue", citing) == nil {
			t.Fatalf("as_of=%q: exclusion must omit %s and keep %s, got %+v", asOf, w.issue, citing, got.Results)
		}
	}
}

func TestHistoricalSearchLeadsWithNamedIssuesInQueryOrder(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "KEYS", "Navigation instruments", "")
	second := apitest.CreateSearchIssue(t, w.handler, "KEYS", "Tide gauge", "")
	third := apitest.CreateSearchIssue(t, w.handler, "KEYS", "Harbour logbook", "")
	cut := w.Cut(t)
	w.Fill(t, cut)

	want := []string{third, w.issue, second}
	query := url.Values{
		"q":             {strings.Join(want, " ") + " " + third},
		"keywords_only": {"true"},
		"limit":         {"3"},
	}
	for _, mode := range []string{"present", "historical"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "historical" {
				query.Set(core.AsOfParameterForTest, cut.String())
			}
			got := apitest.SearchResponse(t, w.handler, query.Encode())
			var ids []string
			for _, hit := range got.Results {
				if hit.Kind != "issue" || hit.Rank < searchkit.SearchOwnKeyLeadForTest {
					t.Errorf("hit %s (%s) did not get the named issue lead: %v", hit.ID, hit.Kind, hit.Rank)
				}
				ids = append(ids, hit.ID)
			}
			if !slices.Equal(ids, want) {
				t.Fatalf("named issues = %v; want query order %v", ids, want)
			}
		})
	}
}

func TestSearchReadsTheKeysALongerQueryNames(t *testing.T) {
	t.Parallel()
	many := make([]string, contracts.SearchKindDepth+1)
	for index := range many {
		many[index] = fmt.Sprintf("CORE-%d", index+1)
	}
	for _, c := range []struct {
		query string
		keys  []string
	}{
		{"CORE-977 census grades", []string{"CORE-977"}},
		{"census grades core-977", []string{"CORE-977"}},
		{"core-012 then CORE-12", []string{"CORE-12"}},
		{"CORE-2 CORE-1 CORE-2", []string{"CORE-2", "CORE-1"}},
		{`"CORE-977 census" grades`, []string{"CORE-977"}},
		{`"two -CORE-977" grades`, []string{"CORE-977"}},
		{"CORE-977's census", []string{"CORE-977"}},
		{"(CORE-1042), notes", []string{"CORE-1042"}},
		{"see dispatch://CORE-1042/spec", []string{"CORE-1042"}},
		{"CORE-977 or census OR CORE-3", []string{"CORE-977", "CORE-3"}},
		{"<CORE-999> census", []string{"CORE-999"}},
		{"gpt-4 tokenizer", []string{"GPT-4"}},
		{strings.Join(many, " "), many[:contracts.SearchKindDepth]},
		{"-CORE-977 census", []string{}},
		{"census -CORE-1 CORE-2", []string{"CORE-2"}},
		{`-"two CORE-977" census`, []string{}},
		{`- "CORE-977" census`, []string{}},
		{"(-CORE-977) census", []string{}},
		{"CORE-0 census", []string{}},
		{"infra-0 retry", []string{}},
		{"CORE-000 census", []string{}},
		{"x-1 census", []string{}},
		{"ABCDEFGHIJK-1 census", []string{}},
		{"CORE-1234567890 census", []string{}},
		{"core-12abc census", []string{}},
		{"snake_CORE-12 census", []string{}},
		{"éCORE-1 notes", []string{}},
		{"CORE-1é notes", []string{}},
		{"CORE-1２ notes", []string{}},
		{"zlib-1.3.1 inflate", []string{}},
		{"linux-6.8 build", []string{}},
		{"CORE-1042.md notes", []string{"CORE-1042"}},
		{"see CORE-1042.", []string{"CORE-1042"}},
		{"CORE-1042.x and CORE-7.", []string{"CORE-1042", "CORE-7"}},
		{"CORE 1042 census", []string{}},
		{"linux 5 kernel", []string{}},
		{"deploy 5 now", []string{}},
	} {
		if keys := searchkit.SearchKeysInForTest(searchkit.SearchReadingWordsOfForTest(searchkit.ReadSearchQueryForTest(c.query))); !slices.Equal(keys, c.keys) {
			t.Errorf("%q names %q, want %q", c.query, keys, c.keys)
		}
	}
	for _, c := range []struct {
		query  string
		keys   []string
		number int
	}{
		{"CORE-12", []string{"CORE-12"}, 0},
		{"CORE-0", nil, 0},
		{"core 000", nil, 0},
		{"core0", nil, 0},
		{"core10", []string{"CORE-10"}, 0},
	} {
		if keys, number := searchkit.SearchKeyFormsForTest(c.query); !slices.Equal(keys, c.keys) || number != c.number {
			t.Errorf("searchKeyForms(%q) = %q, %d; want %q, %d", c.query, keys, number, c.keys, c.number)
		}
	}
}
