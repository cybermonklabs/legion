package pmdoc

import (
	"strings"
	"testing"
)

// A code span whose text ends with a line ending is written with its closing backticks at the start
// of the line after it. Where the span is closed with three backticks or more, as code holding a
// backtick and two backticks in a row needs, that line is a fence: both readers open a fenced code
// block on it, which ends the paragraph with the span unclosed and takes every block after it into
// the code block. A person who deletes the spaces after a code span's last line ending in the editor
// makes such a tree, and the stored text would read back with the rest of the document as code. The
// closing backticks are the text after that line ending as it is written, which the browser editor's
// writer's backtick `atBreak` pattern matches, so the span must read back whole in its paragraph and
// its container, with that line ending kept or written as a space, and the block after it must stay a
// block of its own.
func TestCodeSpanEndingInALineEndingReadsBackInItsParagraph(t *testing.T) {
	t.Parallel()
	text := func(value string) *Node { return &Node{Type: "text", Text: value} }
	code := func(value string) *Node {
		return &Node{Type: "text", Text: value, Marks: []Mark{{Type: "inlineCode"}}}
	}
	paragraph := func(children ...*Node) *Node { return &Node{Type: "paragraph", Children: children} }
	quote := func(blocks ...*Node) *Node { return &Node{Type: "blockquote", Children: blocks} }
	doc := func(blocks ...*Node) *Node { return &Node{Type: "doc", Children: blocks} }

	for _, value := range []string{"`a``\n", "`a``\r\n", "a``\n", "``\n"} {
		for _, place := range []struct {
			name    string
			holding func(*Node) *Node
		}{
			{"at the top level", func(p *Node) *Node { return p }},
			{"in a quote", func(p *Node) *Node { return quote(p) }},
		} {
			t.Run(place.name+": "+strings.ReplaceAll(strings.ReplaceAll(value, "\r", `\r`), "\n", `\n`), func(t *testing.T) {
				t.Parallel()
				tree := doc(place.holding(paragraph(text("a "), code(value))), paragraph(text("next")))
				markdown, err := Render(tree)
				if err != nil {
					t.Fatalf("Render() = %v", err)
				}
				back, err := Parse(markdown)
				if err != nil {
					t.Fatalf("Parse(%q) = %v", markdown, err)
				}
				joined := strings.TrimRight(value, "\r\n") + " "
				for _, reads := range []string{value, joined} {
					if back.Equal(doc(place.holding(paragraph(text("a "), code(reads))), paragraph(text("next")))) {
						return
					}
				}
				got, _ := back.JSON()
				t.Fatalf("Render() = %q reads back as %s, want the paragraph with the code %q or %q in it and the paragraph next after it", markdown, got, value, joined)
			})
		}
	}
}
