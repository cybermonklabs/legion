package api

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// TestReadSearchQuery holds readSearchQuery to its reading of each query; a row that names a
// reading in a comment is what Postgres 18's websearch_to_tsquery answers for its query. A
// negated phrase is one excluded term and no word, closed or not; inside a phrase - and or are no
// operators; a quote inside a term opens a phrase, and the text after a closing quote starts a
// new term; a dash negates the next word or phrase, an even count of them not at all, and or
// cancels it; a query of every operator leaves its plain words alone in words; and a term of no
// letter or digit is no word. excludedWords writes each excluded term back as the fallback's
// websearch_to_tsquery must read it, a phrase quoted and a word bare, and firstTerm and operators
// read the same reading.
func TestReadSearchQuery(t *testing.T) {
	t.Parallel()
	phrase, or, exclude := contracts.SearchOperatorPhrase, contracts.SearchOperatorOr, contracts.SearchOperatorExclude
	for _, row := range []struct {
		query           string
		words, excluded []string
		or, phrase      bool
		excludedWords   string
		firstTerm       string
		operators       []string
	}{
		{query: `-"two words" x`, words: []string{"x"}, excluded: []string{"two words"}, phrase: true,
			excludedWords: `-"two words"`, firstTerm: "x", operators: []string{phrase, exclude}},
		{query: `-"two`, excluded: []string{"two"}, excludedWords: "-two", operators: []string{exclude}},
		{query: `-"two"`, excluded: []string{"two"}, phrase: true, excludedWords: "-two", operators: []string{phrase, exclude}},
		{query: `alpha -beta "gamma delta" OR epsilon`, words: []string{"alpha", "gamma", "delta", "epsilon"},
			excluded: []string{"beta"}, or: true, phrase: true, excludedWords: "-beta", firstTerm: "alpha",
			operators: []string{phrase, or, exclude}},
		// 'alpha' & !'beta'
		{query: `alpha - & beta`, words: []string{"alpha"}, excluded: []string{"beta"}, excludedWords: "-beta",
			firstTerm: "alpha", operators: []string{exclude}},
		{query: `-beta -zeta`, excluded: []string{"beta", "zeta"}, excludedWords: "-beta -zeta", operators: []string{exclude}},
		{query: `-"two words" -zeta x`, words: []string{"x"}, excluded: []string{"two words", "zeta"}, phrase: true,
			excludedWords: `-"two words" -zeta`, firstTerm: "x", operators: []string{phrase, exclude}},
		// 'alpha' <-> 'beta'
		{query: `"alpha -beta"`, words: []string{"alpha", "beta"}, phrase: true, firstTerm: "alpha", operators: []string{phrase}},
		// 'alpha' <2> 'beta'
		{query: `"alpha or beta"`, words: []string{"alpha", "or", "beta"}, phrase: true, firstTerm: "alpha", operators: []string{phrase}},
		// !( 'two' <-> 'word' ) & 'x'
		{query: `-"two words"x`, words: []string{"x"}, excluded: []string{"two words"}, phrase: true,
			excludedWords: `-"two words"`, firstTerm: "x", operators: []string{phrase, exclude}},
		// 'alpha' & 'beta' <-> 'gamma'
		{query: `alpha"beta gamma"`, words: []string{"alpha", "beta", "gamma"}, phrase: true, firstTerm: "alpha",
			operators: []string{phrase}},
		// 'two' <-> 'word'
		{query: `"two words`, words: []string{"two", "words"}, firstTerm: "two", operators: []string{}},
		// !( 'two' <-> 'word' )
		{query: `-"two words`, excluded: []string{"two words"}, excludedWords: `-"two words"`, operators: []string{exclude}},
		// 'x' & !'two'
		{query: `x -"two"`, words: []string{"x"}, excluded: []string{"two"}, phrase: true, excludedWords: "-two",
			firstTerm: "x", operators: []string{phrase, exclude}},
		// 'alpha'
		{query: `-"" alpha`, words: []string{"alpha"}, phrase: true, firstTerm: "alpha", operators: []string{phrase}},
		// 'b', since a is a stop word, which this reading does not know
		{query: `"a"b`, words: []string{"a", "b"}, phrase: true, firstTerm: "a", operators: []string{phrase}},
		// 'alpha'
		{query: `or alpha`, words: []string{"alpha"}, or: true, firstTerm: "alpha", operators: []string{or}},
		// 'alpha'
		{query: `alpha or`, words: []string{"alpha"}, or: true, firstTerm: "alpha", operators: []string{or}},
		// 'alpha' & 'beta', since or is a stop word, which this reading does not know
		{query: `alpha -or beta`, words: []string{"alpha", "beta"}, excluded: []string{"or"}, excludedWords: "-or",
			firstTerm: "alpha", operators: []string{exclude}},
		// !'beta'
		{query: `- beta`, excluded: []string{"beta"}, excludedWords: "-beta", operators: []string{exclude}},
		// 'alpha' & !'beta'
		{query: `alpha -& beta`, words: []string{"alpha"}, excluded: []string{"beta"}, excludedWords: "-beta",
			firstTerm: "alpha", operators: []string{exclude}},
		// 'alpha' & !'beta': the dash is not the term's first character, and still negates
		{query: `alpha &- beta`, words: []string{"alpha"}, excluded: []string{"beta"}, excludedWords: "-beta",
			firstTerm: "alpha", operators: []string{exclude}},
		// 'alpha' & !!'beta'
		{query: `alpha - - beta`, words: []string{"alpha", "beta"}, firstTerm: "alpha", operators: []string{}},
		// 'alpha' & !!'beta'
		{query: `alpha -- beta`, words: []string{"alpha", "beta"}, firstTerm: "alpha", operators: []string{}},
		// 'alpha' & !!'beta'
		{query: `alpha -&- beta`, words: []string{"alpha", "beta"}, firstTerm: "alpha", operators: []string{}},
		// 'alpha' & !!'beta'
		{query: `alpha --beta`, words: []string{"alpha", "beta"}, firstTerm: "alpha", operators: []string{}},
		// 'alpha' & !!'beta'
		{query: `alpha - -beta`, words: []string{"alpha", "beta"}, firstTerm: "alpha", operators: []string{}},
		// 'alpha' & !( 'two' <-> 'word' )
		{query: `alpha - "two words"`, words: []string{"alpha"}, excluded: []string{"two words"}, phrase: true,
			excludedWords: `-"two words"`, firstTerm: "alpha", operators: []string{phrase, exclude}},
		// 'alpha' & 'beta': the empty phrase takes the negation
		{query: `alpha - "" beta`, words: []string{"alpha", "beta"}, phrase: true, firstTerm: "alpha", operators: []string{phrase}},
		// 'alpha'
		{query: `alpha -`, words: []string{"alpha"}, firstTerm: "alpha", operators: []string{}},
		// 'alpha' & 'beta'
		{query: `alpha - or beta`, words: []string{"alpha", "beta"}, firstTerm: "alpha", operators: []string{}},
		// 'alpha' | !'beta'
		{query: `alpha or - beta`, words: []string{"alpha"}, excluded: []string{"beta"}, or: true, excludedWords: "-beta",
			firstTerm: "alpha", operators: []string{or, exclude}},
		// 'alpha' & 'beta'
		{query: `alpha-"beta"`, words: []string{"alpha", "beta"}, phrase: true, firstTerm: "alpha", operators: []string{phrase}},
		// 'alpha' & !'beta' & 'gamma'
		{query: `alpha -beta- gamma`, words: []string{"alpha", "gamma"}, excluded: []string{"beta"}, excludedWords: "-beta",
			firstTerm: "alpha", operators: []string{exclude}},
	} {
		t.Run(row.query, func(t *testing.T) {
			reading := readSearchQuery(row.query)
			if !slices.Equal(reading.words, row.words) || !slices.Equal(reading.excluded, row.excluded) ||
				reading.or != row.or || reading.phrase != row.phrase {
				t.Errorf("readSearchQuery(%q) = words %q, excluded %q, or %t, phrase %t; want words %q, excluded %q, or %t, phrase %t",
					row.query, reading.words, reading.excluded, reading.or, reading.phrase, row.words, row.excluded, row.or, row.phrase)
			}
			if got := reading.excludedWords(); got != row.excludedWords {
				t.Errorf("excludedWords of %q = %q, want %q", row.query, got, row.excludedWords)
			}
			if got := reading.firstTerm(); got != row.firstTerm {
				t.Errorf("firstTerm of %q = %q, want %q", row.query, got, row.firstTerm)
			}
			if got := reading.operators(); !slices.Equal(got, row.operators) {
				t.Errorf("operators of %q = %q, want %q", row.query, got, row.operators)
			}
		})
	}
}
