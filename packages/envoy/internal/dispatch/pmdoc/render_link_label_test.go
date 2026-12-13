package pmdoc

import (
	"math/rand/v2"
	"strings"
	"testing"
)

// oldLinkLabelBrackets, oldBracketsBalance and oldLinkLabel are linkLabelBrackets, bracketsBalance
// and linkLabel from 49c6a355c8d3758573cd917e23fd7599fdb0198b, escape.go, unchanged except for
// their names and paragraphEscapedBracket written as its value.
func oldLinkLabelBrackets(label string) labelBrackets {
	if oldBracketsBalance(label, false) {
		return labelBracketsWritten
	}
	if oldBracketsBalance(label, true) {
		return labelBracketsParagraph
	}
	return labelBracketsEscaped
}

func oldBracketsBalance(value string, paragraphRule bool) bool {
	depth := 0
	for offset := 0; offset < len(value); offset++ {
		switch value[offset] {
		case '[':
			depth++
		case '\x00':
			if !paragraphRule {
				depth++
			}
		case ']':
			depth--
			if depth < 0 {
				return false
			}
		}
	}
	return depth == 0
}

func oldLinkLabel(nodes []*Node, index int, link Mark) string {
	var label strings.Builder
	for _, node := range nodes[index:] {
		if node.Type != "text" {
			break
		}
		marks := visibleMarks(node.Marks)
		if len(marks) == 0 || !sameMark(marks[0], link) {
			break
		}
		if HasMark(node, "inlineCode") {
			continue
		}
		scan := newForwardScan(node.Text)
		for offset := 0; offset < len(node.Text); offset++ {
			if node.Text[offset] == '[' && linkOpener(node.Text, offset, scan) {
				label.WriteByte('\x00')
				continue
			}
			label.WriteByte(node.Text[offset])
		}
	}
	return label.String()
}

// Each link opener decides its label's brackets exactly as 49c6a355 did by joining the label's text
// at every opener: labels that cross nodes and marks, code spans inside them, `[` the paragraph
// rule escapes, NUL, other links and other marks outermost, a link opened at a node whose outermost
// mark is not that link, and openers taken in node order with the two links interleaved, as a run
// takes them, so the balances one opener computed are read again by a later opener of the label.
func TestLinkLabelsMatchTheOldLinkLabel(t *testing.T) {
	t.Parallel()
	links := []Mark{
		{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://a.test")}}},
		{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://b.test")}}},
	}
	pieces := []string{"[", "]", "[x](", "]:", "\x00", "a", " ", "[^1]", "](y)", "*"}
	rng := rand.New(rand.NewPCG(3829, 0x49c6a355))
	compared := 0
	for sample := range 20_000 {
		nodes := make([]*Node, rng.IntN(10)+1)
		for i := range nodes {
			if rng.IntN(15) == 0 {
				nodes[i] = &Node{Type: "hardbreak"}
				continue
			}
			var text strings.Builder
			for range rng.IntN(6) + 1 {
				text.WriteString(pieces[rng.IntN(len(pieces))])
			}
			node := &Node{Type: "text", Text: text.String()}
			if rng.IntN(5) != 0 {
				node.Marks = append(node.Marks, links[rng.IntN(len(links))])
			}
			if rng.IntN(3) == 0 {
				node.Marks = append(node.Marks, Mark{Type: "strong"})
			}
			if rng.IntN(6) == 0 {
				node.Marks = append(node.Marks, Mark{Type: "inlineCode"})
			}
			nodes[i] = node
		}
		doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: nodes}}}
		sortNodeMarks(doc)
		for _, opened := range [][]Mark{links[:1], links[1:], links} {
			var labels linkLabels
			for index := range nodes {
				for _, link := range opened {
					want := oldLinkLabelBrackets(oldLinkLabel(nodes, index, link))
					if got := labels.labelBrackets(nodes, index, link); got != want {
						t.Fatalf("sample %d index %d link %v: got %d, want %d for %#v", sample, index, link, got, want, nodes)
					}
					compared++
				}
			}
		}
	}
	if compared == 0 {
		t.Fatal("no opener was compared")
	}
}
