package api

import (
	"slices"
	"testing"
)

// readSearchQuery's words are the plain words websearch_to_tsquery reads as positive, and none it
// negates: a dash before a word or a phrase negates it, after a space or one of tsquery's own
// operator characters, a pair of dashes does not, `or` is the operator unless a dash waits for
// it, and a quoted phrase's words are words, its inner dashes its own. Each row's negation is
// Postgres's: websearch_to_tsquery('english', `x (-y)`) is 'x' & !'y', and of `x,-y` it is
// 'x' <-> 'y'.
func TestReadSearchQueryKeepsNoWordTheQueryExcludes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		query string
		words []string
	}{
		{"navigation sextant", []string{"navigation", "sextant"}},
		{`-"two words" x`, []string{"x"}},
		{`x -"two words`, []string{"x"}},
		{`- "two words" x`, []string{"x"}},
		{`fox or -"quick brown"`, []string{"fox"}},
		{"alpha - beta", []string{"alpha"}},
		{"alpha -beta", []string{"alpha"}},
		{"alpha -- beta", []string{"alpha", "beta"}},
		{`--"quick brown"`, []string{"quick", "brown"}},
		{`"red -ferry"`, []string{"red", "ferry"}},
		{`alpha"beta gamma"`, []string{"alpha", "beta", "gamma"}},
		{"alpha(-beta)", []string{"alpha"}},
		{"x |-y", []string{"x"}},
		{"x ,-y", []string{"x", ",-y"}},
		{"-or beta", []string{"beta"}},
		{"alpha OR beta", []string{"alpha", "beta"}},
		{"the of and", []string{"the", "of", "and"}},
		{"-sextant", nil},
		{"- & --", nil},
	} {
		if words := readSearchQuery(c.query).words; !slices.Equal(words, c.words) {
			t.Errorf("%q reads words %q, want %q", c.query, words, c.words)
		}
	}
}
