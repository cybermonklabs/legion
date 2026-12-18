package pmdoc

import (
	"slices"
	"testing"
)

// The labels markdown defines are the definitions its parse holds, each once, in order: a
// `[^label]:` line inside a fenced or an indented code block is code and defines nothing, where a
// match of the line alone counted it, and a batch then wrote a reference to it that no definition
// of the document answers (INFRA-4345 R5).
func TestTheFootnoteLabelsMarkdownDefinesAreTheDefinitionsItsParseHolds(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, markdown string
		want           []string
	}{
		{"a definition", "[^1]: Each range is a note.\n", []string{"1"}},
		{"a definition after a paragraph referring to it", "It happens.[^1]\n\n[^1]: Each range is a note.\n", []string{"1"}},
		{"a leading byte order mark stays fragment text", "\ufeff[^first]: Not a definition.\n\n[^later]: A definition.\n", []string{"later"}},
		{"two definitions and a repeat, in order", "[^b]: Second.\n\n[^a]: First.\n\n[^b]: Again.\n", []string{"b", "a"}},
		{"a definition line in a fenced code block", "```\n[^1]: Each range is a note.\n```\n", nil},
		{"a definition line in a fenced code block in a quote", "> ```\n> [^1]: Each range is a note.\n> ```\n", nil},
		{"a definition line in an indented code block", "Text.\n\n    [^1]: Each range is a note.\n", nil},
		{"a reference alone", "It happens.[^1]\n", nil},
		{"no footnote syntax", "Text.\n", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := DefinedFootnoteLabels(test.markdown); !slices.Equal(got, test.want) {
				t.Fatalf("DefinedFootnoteLabels(%q) = %q, want %q", test.markdown, got, test.want)
			}
		})
	}
}
