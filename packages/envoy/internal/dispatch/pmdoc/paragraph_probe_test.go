package pmdoc

import "testing"

// A code span's line endings and inline HTML on the line a hard break opens, in one paragraph, are
// each judged after a head of the paragraph's containers (containerProbeHead), which each builds
// its own way: an item wider than two columns opens with a number for the code span and with a
// bullet and spaces for the HTML, and a footnote definition with its own label. Go writes both as
// it wrote them before the two writers shared the head and the reading of the paragraph's lines,
// and reads the paragraph back. The browser editor's reading of the HTML's later lines is held by
// packages/proof-editor/tests/hard-break-before-html.test.ts.
func TestACodeSpanAndInlineHTMLInOneParagraphKeepTheirOwnHeads(t *testing.T) {
	t.Parallel()
	rows := []struct{ container, want string }{
		{"10. ", "10. x `a - b` y\\\n    <span a=\"\n        - c\n\">a</i>\n"},
		{"- ", "- x `a - b` y\\\n  <span a=\"\n      - c\n\">a</i>\n"},
		{"> ", "> x `a - b` y\\\n> <span a=\"\n>     - c\n\">a</i>\n"},
		{"x[^1]\n\n[^1]: ", "x[^1]\n\n[^1]: x `a - b` y\\\n    <span a=\"\n        - c\n\">a</i>\n"},
		{"1. > ", "1. > x `a - b` y\\\n   > <span a=\"\n   >     - c\n\">a</i>\n"},
	}
	for _, row := range rows {
		doc, err := Parse(row.container + "x `probe` y\\\n<i>a</i>\n")
		if err != nil {
			t.Fatal(err)
		}
		Walk(doc, func(n *Node) bool {
			if n.Type == "text" && n.Text == "probe" {
				n.Text = "a\n- b"
			}
			if n.Type == "html" && attrsOf[HTMLAttrs](n.Attrs.Core).Value.Value() == "<i>" {
				n.Attrs.Core = HTMLAttrs{Value: Some("<span a=\"\n- c\n\">")}
			}
			return true
		})
		r, err := render(doc, maxSpanCells)
		if err != nil {
			t.Fatal(err)
		}
		if got := r.b.String(); got != row.want {
			t.Errorf("in %q Go writes %q, want %q", row.container, got, row.want)
			continue
		}
		back, err := ParseRendering(row.want)
		if err != nil {
			t.Fatal(err)
		}
		if !back.Equal(r.writtenTree()) {
			t.Errorf("in %q Go reads %q back as another tree", row.container, row.want)
		}
	}
}
