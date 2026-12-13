package pmdoc

import (
	"testing"
)

// A code line that takesCodeLineIndent matches is written behind its containers' prefix, also
// where a quote is inside a list item. Go's reader reads each source below back unchanged, and Go's
// write path, which reads each CR LF as a line feed (LineFeeds), reads the same code with line
// feeds, so each of its line endings changes nothing, and Go writes it back with the same bytes. A
// line holding a typed block's opening, which the write path refuses on a paragraph's later line,
// changes the paragraph instead: testdata/code-span-lines.json holds those rows.
func TestCodeSpanInANestedQuoteKeepsALineThatChangesNothing(t *testing.T) {
	t.Parallel()
	codeOf := func(tree *Node) string {
		var code string
		Walk(tree, func(n *Node) bool {
			if HasMark(n, "inlineCode") {
				code = n.Text
			}
			return true
		})
		return code
	}
	for _, row := range []struct{ name, source, code string }{
		{
			"a quote in a list item, with no line after a typed block's opening",
			"1. > a `b\r\n   >     :::requirement{#r}`\n",
			"b\r\n    :::requirement{#r}",
		},
		{
			"a quote in a list item, before a heading's marker",
			"1. > a `b\r\n   >     # c\r\nd`\n",
			"b\r\n    # c\r\nd",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			tree, err := Parse(row.source)
			if err != nil {
				t.Fatal(err)
			}
			if code := codeOf(tree); code != row.code {
				t.Fatalf("source %q reads the code as %q, want %q", row.source, code, row.code)
			}
			stored, err := ParseForWrite(row.source, nil)
			if err != nil {
				t.Fatalf("Go's write path refuses %q: %v", row.source, err)
			}
			if code := codeOf(stored); code != LineFeeds(row.code) {
				t.Fatalf("Go's write path reads %q's code as %q, want %q", row.source, code, LineFeeds(row.code))
			}
			written, err := Render(tree)
			if err != nil {
				t.Fatal(err)
			}
			if written != row.source {
				t.Fatalf("Render() = %q, want the source's bytes %q, which read back unchanged", written, row.source)
			}
		})
	}
}
