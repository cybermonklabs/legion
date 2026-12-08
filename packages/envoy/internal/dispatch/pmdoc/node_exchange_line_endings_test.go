package pmdoc

import "testing"

// Exchange bodies for code and front matter are exact data, not canonical Markdown. The
// canonical writer's literal normalization must not change their stored line endings.
func TestExchangeKeepsExactBodyLineEndings(t *testing.T) {
	t.Parallel()
	const body = "key: a\rb\r\nlast\r"
	for _, typ := range []string{"code_block", "frontmatter"} {
		t.Run(typ, func(t *testing.T) {
			doc := &Node{Type: "doc", Children: []*Node{{
				Type: typ, Attrs: Attrs{BlockID: Some("literal")},
				Children: []*Node{{Type: "text", Text: body}},
			}}}
			written := renderExchangeForTest(t, doc)
			read := parseExchangeForTest(t, written)
			if len(read.Doc.Children) != 1 || read.Doc.Children[0].Type != typ {
				t.Fatalf("exchange read = %+v, want one %s", read.Doc.Children, typ)
			}
			if got := TextContent(read.Doc.Children[0]); got != body {
				t.Errorf("exchange body = %q, want original bytes %q", got, body)
			}
			if again := renderExchangeForTest(t, read.Doc); again != written {
				t.Errorf("exchange changed after a read and write:\n%s\nwant:\n%s", again, written)
			}
		})
	}
}
