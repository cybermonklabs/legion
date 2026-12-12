package pmdoc

import (
	"testing"
)

// A code line that takesCodeLineIndent matches is written behind its containers' prefix, also
// where a quote is inside a list item or a footnote. Both readers read each source below back
// unchanged, so each of its line endings changes nothing, and Go writes it back with the same bytes.
func TestCodeSpanInANestedQuoteKeepsALineThatChangesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, source, code string }{
		{
			"a quote in a list item",
			"1. > a `b\r\n   >     :::requirement{#r}\r\nc`\n",
			"b\r\n    :::requirement{#r}\r\nc",
		},
		{
			"a quote in a footnote",
			"x[^1]\n\n[^1]: > a `b\r\n    >     :::requirement{#r}\r\nc`\n",
			"b\r\n    :::requirement{#r}\r\nc",
		},
		{
			"control: a quote in a list item, with no line after",
			"1. > a `b\r\n   >     :::requirement{#r}`\n",
			"b\r\n    :::requirement{#r}",
		},
		{
			"control: a quote in a list item, before a heading's marker",
			"1. > a `b\r\n   >     # c\r\nd`\n",
			"b\r\n    # c\r\nd",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			tree, err := Parse(row.source)
			if err != nil {
				t.Fatal(err)
			}
			var code string
			Walk(tree, func(n *Node) bool {
				for _, mark := range n.Marks {
					if mark.Type == "inlineCode" {
						code = n.Text
					}
				}
				return true
			})
			if code != row.code {
				t.Fatalf("source %q reads the code as %q, want %q", row.source, code, row.code)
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
