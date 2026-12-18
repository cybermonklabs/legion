package api

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// readSearchQuery's words are the plain words websearch_to_tsquery reads as positive, and none it
// negates: a dash before a word or a phrase negates it, after a space or one of tsquery's own
// operator characters, a pair of dashes does not, a bare `or` is no word, and a quoted phrase's
// words are words, its inner dashes its own.
//
// Each row carries Postgres's own reading of its query beside the words, under the simple
// configuration, which keeps every word as a lexeme and so shows which are negated, and the test
// reads it from the database: a change of either side - this package's reader or Postgres's
// parser - fails the row rather than leaving the two to drift apart. A word is in a row's words
// exactly where its lexeme stands outside every `!` of the tsquery, or is `or`, which the english
// configuration search reads with drops as a stop word.
func TestReadSearchQueryKeepsNoWordTheQueryExcludes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, c := range []struct {
		query   string
		words   []string
		tsquery string
	}{
		{"navigation sextant", []string{"navigation", "sextant"}, `'navigation' & 'sextant'`},
		{`-"two words" x`, []string{"x"}, `!( 'two' <-> 'words' ) & 'x'`},
		{`x -"two words`, []string{"x"}, `'x' & !( 'two' <-> 'words' )`},
		{`- "two words" x`, []string{"x"}, `!( 'two' <-> 'words' ) & 'x'`},
		{`-"quick brown"`, nil, `!( 'quick' <-> 'brown' )`},
		{`fox or -"quick brown"`, []string{"fox"}, `'fox' | !( 'quick' <-> 'brown' )`},
		{"alpha - beta", []string{"alpha"}, `'alpha' & !'beta'`},
		{"alpha -beta", []string{"alpha"}, `'alpha' & !'beta'`},
		{"alpha -- beta", []string{"alpha", "beta"}, `'alpha' & !!'beta'`},
		{`--"quick brown"`, []string{"quick", "brown"}, `!!( 'quick' <-> 'brown' )`},
		{`"red -ferry"`, []string{"red", "ferry"}, `'red' <-> 'ferry'`},
		{`alpha"beta gamma"`, []string{"alpha", "beta", "gamma"}, `'alpha' & 'beta' <-> 'gamma'`},
		{"alpha(-beta)", []string{"alpha"}, `'alpha' & !'beta'`},
		{"x |-y", []string{"x"}, `'x' & !'y'`},
		{"x &-y", []string{"x"}, `'x' & !'y'`},
		{"x !-y", []string{"x"}, `'x' & !'y'`},
		{"x <-y", []string{"x"}, `'x' & !'y'`},
		{"x ,-y", []string{"x", ",-y"}, `'x' & 'y'`},
		{"- or beta", []string{"beta"}, `!'or' & 'beta'`},
		{"alpha OR beta", []string{"alpha", "beta"}, `'alpha' | 'beta'`},
		{"x or", []string{"x"}, `'x' & 'or'`},
		{"the of and", []string{"the", "of", "and"}, `'the' & 'of' & 'and'`},
		{"-sextant", nil, `!'sextant'`},
		{"- & --", nil, ``},
	} {
		if words := readSearchQuery(c.query).words; !slices.Equal(words, c.words) {
			t.Errorf("%q reads words %q, want %q", c.query, words, c.words)
		}
		var tsquery string
		if err := database.Pool.QueryRow(t.Context(), `select websearch_to_tsquery('simple', $1)::text`, c.query).Scan(&tsquery); err != nil {
			t.Fatalf("read Postgres's reading of %q: %v", c.query, err)
		}
		if tsquery != c.tsquery {
			t.Errorf("Postgres reads %q as %s, want %s: the row's words were checked against that reading", c.query, tsquery, c.tsquery)
		}
	}
}
