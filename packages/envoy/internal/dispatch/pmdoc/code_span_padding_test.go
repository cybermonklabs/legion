package pmdoc

import (
	"strings"
	"testing"
)

// A code span whose text begins and ends with a space and is not made of spaces alone is written
// with one more space at each end, and CommonMark's reader takes one space off each end again: a
// tab is no space. Go's reader must read such a span back as the browser editor's reader does. A
// code value of spaces and a tab with a line ending is one, since its line ending is written as a
// space before the closing fence, and so is the code of a space, a tab and a space, which must read
// back as it was after each write, so that it does not grow at each save.
func TestCodeSpanOfSpacesAndATabReadsBackWithoutItsPadding(t *testing.T) {
	t.Parallel()
	text := func(value string) *Node { return &Node{Type: "text", Text: value} }
	code := func(value string) *Node {
		return &Node{Type: "text", Text: value, Marks: []Mark{{Type: "inlineCode"}}}
	}
	paragraph := func(children ...*Node) *Node { return &Node{Type: "paragraph", Children: children} }
	quote := func(blocks ...*Node) *Node { return &Node{Type: "blockquote", Children: blocks} }
	doc := func(blocks ...*Node) *Node { return &Node{Type: "doc", Children: blocks} }

	for _, row := range []struct{ value, reads string }{
		{"\n\t ", " \t "},
		{"\r\n\t ", " \t "},
		{" \t\n", " \t "},
		{" \t\r", " \t "},
		{" \t\r\n", " \t "},
		{" \t ", " \t "},
	} {
		for _, place := range []struct {
			name    string
			holding func(*Node) *Node
		}{
			{"at the top level", func(p *Node) *Node { return p }},
			{"in a quote", func(p *Node) *Node { return quote(p) }},
		} {
			name := strings.NewReplacer("\r", `\r`, "\n", `\n`, "\t", `\t`).Replace(row.value)
			t.Run(place.name+": "+name, func(t *testing.T) {
				t.Parallel()
				want := doc(place.holding(paragraph(text("a "), code(row.reads))), paragraph(text("next")))
				tree := doc(place.holding(paragraph(text("a "), code(row.value))), paragraph(text("next")))
				// Two writes and reads: the second starts from what the first read back.
				for round := 1; round <= 2; round++ {
					markdown, err := Render(tree)
					if err != nil {
						t.Fatalf("write %d: Render() = %v", round, err)
					}
					back, err := Parse(markdown)
					if err != nil {
						t.Fatalf("write %d: Parse(%q) = %v", round, markdown, err)
					}
					if !back.Equal(want) {
						got, _ := back.JSON()
						t.Fatalf("write %d: Render() = %q reads back as %s, want the code %q", round, markdown, got, row.reads)
					}
					tree = back
				}
			})
		}
	}
}
