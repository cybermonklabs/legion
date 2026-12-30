package websearch

import (
	"slices"
	"strings"
	"testing"
)

// TestKeywordsCutAQuestionIntoShortQueries holds the reduction a keyword engine needs: the
// filler of a sentence gone, the rest in queries of at most six words, at most as many queries
// as the caller asked for, and never an empty query, which would find nothing.
func TestKeywordsCutAQuestionIntoShortQueries(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		query   string
		queries int
		want    []string
	}{
		{name: "a question loses its filler", queries: 3,
			query: "What are the best ways to invest money for a beginner?",
			want:  []string{"best ways invest money beginner"}},
		{name: "a long question is cut into queries of six words", queries: 3,
			query: "Which California tenant security deposit return law changed after landlords raised rents sharply last winter",
			want: []string{"California tenant security deposit return law",
				"changed after landlords raised rents sharply", "last winter"}},
		{name: "no more queries than asked for", queries: 1,
			query: "Which California tenant security deposit return law changed after landlords raised rents sharply last winter",
			want:  []string{"California tenant security deposit return law"}},
		{name: "a question of filler alone keeps its words", queries: 2,
			query: "What is it about?", want: []string{"What is it about"}},
		{name: "keywords are already keywords", queries: 3,
			query: "astrolabe altitude measurement", want: []string{"astrolabe altitude measurement"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := Keywords(row.query, row.queries)
			if !slices.Equal(got, row.want) {
				t.Fatalf("Keywords(%q, %d) = %q, want %q", row.query, row.queries, got, row.want)
			}
			for _, query := range got {
				if words := strings.Fields(query); len(words) == 0 || len(words) > keywordsMost {
					t.Errorf("the query %q holds %d words, want one to %d", query, len(words), keywordsMost)
				}
			}
		})
	}
	if got := Keywords("astrolabe altitude", 0); len(got) != 1 {
		t.Errorf("Keywords of no queries = %q, want the one query a search needs", got)
	}
}
