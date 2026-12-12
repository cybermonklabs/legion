package pmdoc

import "testing"

// An exchange carries a paragraph's inline content as the canonical rendering writes it, and that
// rendering writes a code span's line ending as a space before a line that would change the
// paragraph (ExchangeFormat). Such a paragraph reads back with that space, the blocks after it as
// they were, and is written again to the same exchange; a line ending before a line that changes
// nothing reads back as it was.
func TestExchangeReadsACodeSpanLineEndingBackAsTheRenderingWritesIt(t *testing.T) {
	t.Parallel()
	text := func(value string, marks ...Mark) *Node { return &Node{Type: "text", Text: value, Marks: marks} }
	code := Mark{Type: "inlineCode"}
	document := func(value string) *Node {
		return &Node{Type: "doc", Children: []*Node{
			{Type: "paragraph", Attrs: Attrs{BlockID: Some("p")}, Children: []*Node{text("a "), text(value, code)}},
			{Type: "paragraph", Attrs: Attrs{BlockID: Some("q")}, Children: []*Node{text("next")}},
		}}
	}
	for _, row := range []struct{ name, stored, read string }{
		{"a heading's marker", "b\n# c", "b # c"},
		{"a heading's marker after a CRLF", "b\r\n# c", "b # c"},
		{"a line of text", "b\nc", "b\nc"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			exchange := renderExchangeForTest(t, document(row.stored))
			read := parseExchangeForTest(t, exchange)
			if difference := exchangeDifference(document(row.read), read.Doc); difference != "" {
				t.Fatalf("the exchange reads back otherwise than the code %q and the paragraph after it: %s\n%s", row.read, difference, exchange)
			}
			if again := renderExchangeForTest(t, read.Doc); again != exchange {
				t.Fatalf("the exchange read back is written again otherwise: %s", firstDifferentLine(exchange, again))
			}
		})
	}
}
