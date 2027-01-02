package compare_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext/compare"
)

func TestSameWordsReadsTheWordsAndNotTheirSpelling(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, a, b string
		want       bool
	}{
		{"a backslash for a reference", "a &#95;b", `a \_b`, true},
		{"a hexadecimal reference", "a &#x5F;b", `a \_b`, true},
		{"a backslash that the text does not need", `**1\. Every**`, "**1. Every**", true},
		{"an ampersand with and without a backslash", `a \& b`, "a & b", true},
		{"a letter as a reference", "**Which here?**&#67;areful.", "**Which here?**Careful.", true},
		{"a named reference", "&eacute;t&eacute; &amp; co", "été & co", true},
		{"a space as a reference", "a&#32;b", "a b", true},
		{"a space less at the end of an empty line", "```\na\n  \nb\n```", "```\na\n\nb\n```", true},
		{"a link closed out of bold words", "**see** [**x**](u) **y**", "**see [x](u) y**", true},
		{"a reference that stays written out", "&amp;#67;", `\&#67;`, true},
		{"a name that is no reference", "&nosuch; a", `\&nosuch; a`, true},
		{"a name that only starts as a reference does", "&copycat; a", "©cat; a", false},
		{"a lost link definition", "a\n\n[x]: https://example.com/unused\n", "a\n", false},
		{"a changed letter", "one two", "one twO", false},
		{"two words in another order", "one two", "two one", false},
		{"two words that became one", "one two", "onetwo", false},
		{"a word that bold cuts in two", "foo**bar**", "foobar", false},
		{"a lost sign outside ASCII", "done 🎉", "done", false},
		{"a lost dash outside ASCII", "a — b", "a b", false},
		{"a no-break space for a space", "a\u00a0b", "a b", false},
		{"a reference to no character", "a&#0;b", "a\ufffdb", true},
	} {
		for _, texts := range [][2]string{{row.a, row.b}, {row.b, row.a}} {
			if got := compare.SameWords(texts[0], texts[1]); got != row.want {
				t.Errorf("%s: SameWords(%q, %q) = %v, want %v", row.name, texts[0], texts[1], got, row.want)
			}
		}
	}
}

func TestAddsAMarkFindsAMarkThatOnlyTheEditorWrites(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, pmdoc, editor string
		want                bool
	}{
		{"the same text", "a **b** c", "a **b** c", false},
		{"a backslash for a reference", "a &#95;b", `a \_b`, false},
		{"the sign itself for a reference", "a &#95;b", "a _b", false},
		{"the same reference in another form", "a &#95;b", "a &#x5F;b", false},
		{"a letter for a reference", "**a**&#67;b", "**a**Cb", false},
		{"a backslash less", `**1\. Every**`, "**1. Every**", false},
		{"bold that the link does not close", "**see** [**x**](u) **y**", "**see [x](u) y**", false},
		{"a backslash more", "pg_textsearch", `pg\_textsearch`, true},
		{"a backslash more beside one that Go writes too", `\_a_b`, `\_a\_b`, true},
		{"a reference for a letter", "a b", "a&#x20;b", true},
		{"a reference for a sign with a backslash", `a\_b`, "a&#x5F;b", true},
		{"angle brackets around an address", "https://example.com", "<https://example.com>", true},
		{"another rule", "a\n\n---\n", "a\n\n***\n", true},
		{"a mark that moved to another word", "(a) b", "a (b)", true},
		{"one mark of two at the same place", "a--b", "a-b", false},
		{"a backslash before a line break", "a  \nb", "a\\\nb", true},
	} {
		if got := compare.AddsAMark(row.pmdoc, row.editor); got != row.want {
			t.Errorf("%s: AddsAMark(%q, %q) = %v, want %v", row.name, row.pmdoc, row.editor, got, row.want)
		}
	}
}
