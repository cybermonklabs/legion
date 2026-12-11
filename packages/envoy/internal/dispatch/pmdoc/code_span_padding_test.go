package pmdoc

import (
	"strings"
	"testing"
)

// A code span whose text begins and ends with a space or a line ending and is not made of spaces
// and line endings alone is written with one more space at each end, a CR counting as a line
// ending, and CommonMark's reader takes one space or line ending off each end again: a tab is no
// space. Go's reader must read such a span back as the browser editor's reader does. A line ending
// before a closing fence of one backtick changes nothing, so it is kept, and each of these values
// must read back as it was written after each write, so that the code of a space, a tab and a
// space does not grow at each save. A lone CR in code is written as a line feed
// (literalLineFeeds), so it reads back as one.
func TestCodeSpanOfSpacesAndATabReadsBackWithoutItsPadding(t *testing.T) {
	t.Parallel()
	text := func(value string) *Node { return &Node{Type: "text", Text: value} }
	code := func(value string) *Node {
		return &Node{Type: "text", Text: value, Marks: []Mark{{Type: "inlineCode"}}}
	}
	paragraph := func(children ...*Node) *Node { return &Node{Type: "paragraph", Children: children} }
	quote := func(blocks ...*Node) *Node { return &Node{Type: "blockquote", Children: blocks} }
	doc := func(blocks ...*Node) *Node { return &Node{Type: "doc", Children: blocks} }

	for _, value := range []string{"\n\t ", "\r\n\t ", " \t\n", " \t\r", " \t\r\n", " \t "} {
		for _, place := range []struct {
			name    string
			holding func(*Node) *Node
		}{
			{"at the top level", func(p *Node) *Node { return p }},
			{"in a quote", func(p *Node) *Node { return quote(p) }},
		} {
			name := strings.NewReplacer("\r", `\r`, "\n", `\n`, "\t", `\t`).Replace(value)
			t.Run(place.name+": "+name, func(t *testing.T) {
				t.Parallel()
				want := doc(place.holding(paragraph(text("a "), code(LoneCRLineFeeds(value)))), paragraph(text("next")))
				tree := doc(place.holding(paragraph(text("a "), code(value))), paragraph(text("next")))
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
						t.Fatalf("write %d: Render() = %q reads back as %s, want the code %q", round, markdown, got, LoneCRLineFeeds(value))
					}
					tree = back
				}
			})
		}
	}
}
