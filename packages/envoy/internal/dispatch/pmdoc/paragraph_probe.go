package pmdoc

import (
	"strings"

	"github.com/yuin/goldmark/ast"
	gmtext "github.com/yuin/goldmark/text"
)

// The code span writer (codeLineProbe.continues) and the writer of inline HTML after a hard break
// (writeInlineHTML) both judge a line by writing it after a head of the containers the textblock
// stands in and a paragraph line, then reading whether it is still a line of that paragraph. The
// head and the reading are built here once; each writer keeps its own lines, budget and spaces.

// containerProbeHead opens the list items, quotes and footnote definitions the textblock being
// written stands in, each with a marker of its kind, and a paragraph in them of a lone `|`, a line
// no table heads: a line after it, written behind its prefix or lazily, reads as a later line of
// that paragraph would in the textblock. A typed block adds nothing to its lines' prefix, so the
// head opens none. A footnote definition opens with footnote. An item two columns wide opens with
// a bullet. A wider item opens, where numberWide holds, with a number as many digits wide as
// leave one space after its `.`, up to the nine CommonMark allows, since five spaces or more after
// a marker read as one space and indented code; otherwise with a bullet and the item's other
// columns as spaces.
func (r *renderer) containerProbeHead(footnote string, numberWide bool) []byte {
	var head []byte
	previous := ""
	for _, frame := range r.scopes {
		part := strings.TrimPrefix(frame.prefix, previous)
		switch frame.node.Type {
		case "list_item":
			if width := len(part); numberWide && width > 2 {
				digits := min(width-2, 9)
				head = append(append(append(head, "100000000"[:digits]...), '.'), part[digits+1:]...)
			} else {
				head = append(append(head, "- "...), part[min(2, len(part)):]...)
			}
		case "footnote_definition":
			head = append(head, footnote...)
		default:
			head = append(head, part...)
		}
		previous = frame.prefix
	}
	return append(head, '|')
}

// probeParagraphLines reads probe with the reader Parse reads with, refusing its blocks as Parse
// does for reading (refuseBlocks), and gives the lines of its last paragraph or text block where
// the blocks it reads are kinds, in document order, and no others. It gives nil where the reader
// refuses the probe, reads other blocks, or reads no paragraph.
func probeParagraphLines(probe []byte, kinds []ast.NodeKind, reading refusalReading) *gmtext.Segments {
	root, err := blockReader.parse(probe, false, readBackBudget(), fromStart)
	if err != nil || refuseBlocks(root, probe, fromStart.line, reading) != nil {
		return nil
	}
	count := 0
	var paragraph ast.Node
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering || node.Type() != ast.TypeBlock {
			return ast.WalkContinue, nil
		}
		if count == len(kinds) || kinds[count] != node.Kind() {
			count = -1
			return ast.WalkStop, nil
		}
		count++
		if node.Kind() == ast.KindParagraph || node.Kind() == ast.KindTextBlock {
			paragraph = node
		}
		return ast.WalkContinue, nil
	})
	if count != len(kinds) || paragraph == nil {
		return nil
	}
	return paragraph.Lines()
}

// probeBlockKinds is the kind of each block Go's reader reads source as, in document order, or nil
// where it reads none: the head's kinds, which probeParagraphLines holds a probe to.
func probeBlockKinds(source []byte) []ast.NodeKind {
	root, err := blockReader.parse(source, false, readBackBudget(), fromStart)
	if err != nil {
		return nil
	}
	var kinds []ast.NodeKind
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering && node.Type() == ast.TypeBlock {
			kinds = append(kinds, node.Kind())
		}
		return ast.WalkContinue, nil
	})
	return kinds
}
