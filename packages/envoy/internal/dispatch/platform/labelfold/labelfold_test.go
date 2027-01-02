package labelfold

import (
	"strings"
	"testing"
)

var labelPairs = []struct {
	left, right string
	same        bool
}{
	{"Frontend", "FRONTEND", true},
	{"frontend", "Frontend", true},
	{"backend", "frontend", false},
	{"front end", "frontend", false},
	{"\u017f", "s", true},
	{"\u039f\u0394\u039f\u03a3", "\u03bf\u03b4\u03bf\u03c2", true},
	{"\u039f\u0394\u039f\u03a3", "\u03bf\u03b4\u03bf\u03c3", true},
	{"\u00b5", "\u03bc", true},
	{"\u212a", "k", true},
	{"\u212b", "\u00e5", true},
	{"\u1e9e", "\u00df", true},
	{"\u00df", "ss", false},
	{"\u0130", "i", false},
	{"\u0131", "I", false},
	{"\u0131", "i", false},
	{"\u1fd3", "\u0390", true},
	{"\ufb05", "\ufb06", true},
	{"\u01c5", "\u01c6", true},
	{"\u13a0", "\uab70", true},
}

// TestKeyHoldsTwoLabelsAsOneExactlyWhereThePageDoes holds the fold to the pairs that the page's
// label-match.test.ts holds too: a label the page offers finds on the server the labels the page
// counts as that label, and no other. The translate map of Of folds a stored label to the same key,
// as the read's SQL does.
func TestKeyHoldsTwoLabelsAsOneExactlyWhereThePageDoes(t *testing.T) {
	t.Parallel()
	for _, pair := range labelPairs {
		if same := Key(pair.left) == Key(pair.right); same != pair.same {
			t.Errorf("Key(%q) = %q and Key(%q) = %q: one label is %v, want %v", pair.left, Key(pair.left), pair.right, Key(pair.right), same, pair.same)
		}
		picks := Of([]string{pair.left})
		if translated := translate(pair.right, picks.From, picks.To); (translated == picks.Keys[0]) != pair.same {
			t.Errorf("%q through the translate map of %q reads %q against the key %q, want one label %v", pair.right, pair.left, translated, picks.Keys[0], pair.same)
		}
	}
}

func translate(label, from, to string) string {
	froms, tos := []rune(from), []rune(to)
	return strings.Map(func(r rune) rune {
		for index, f := range froms {
			if f == r {
				return tos[index]
			}
		}
		return r
	}, label)
}
