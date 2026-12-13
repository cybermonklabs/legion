package pmdoc

import "github.com/yuin/goldmark/ast"

// The renderer writes an empty link `[]()` before an html node that opens a paragraph's or a
// setext heading's first line where that line would open a block of HTML (firstLineInline), so a
// tree such a node opens reads back. A caller's markdown that writes such a node with no empty link
// before it reached the tree through the reader, which read the line as no block: where that line,
// written again without the empty link, opens a block, the reader read it only by leaving part of
// it out of the tree - a tab after `</kbd>`, or a `<span data-proof>` before `<i>`, which it takes
// as a mark's opening - and the empty link would store the tree without that part. Such a
// paragraph or heading is unguarded (recordUnguardedBlocks), and the checks of the write read the
// document back as it is written with no empty link before those nodes as well (withholdsGuard),
// so the write is refused where that reading is refused or reads otherwise, rather than stored
// without what the reader left out. The rendering a write stores, and the reading it shares
// (WrittenReadBack), are the ones with the empty link.

// parsedHTMLAttr is set on each raw HTML token of a goldmark tree to the html node the conversion
// reads it as (parseInlineMarks), so that a write's parse finds its unguarded nodes
// (unguardedHTMLNodes).
var parsedHTMLAttr = []byte("pmdoc-parsed-html")

// unguardedHTMLNodes is each html node read from a raw HTML token of root that no empty link
// stands right before: the token before it in its parent is no link without text, destination or
// title. A span the reader takes as a mark's opening is a token of its own, so an empty link before
// it reaches no node after it.
func unguardedHTMLNodes(root ast.Node) map[*Node]bool {
	unguarded := map[*Node]bool{}
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		raw, ok := node.(*ast.RawHTML)
		if !entering || !ok {
			return ast.WalkContinue, nil
		}
		if html, read := raw.AttributeString(string(parsedHTMLAttr)); read && !emptyLinkBefore(raw) {
			unguarded[html.(*Node)] = true
		}
		return ast.WalkContinue, nil
	})
	return unguarded
}

func emptyLinkBefore(raw *ast.RawHTML) bool {
	link, ok := raw.PreviousSibling().(*ast.Link)
	return ok && link.FirstChild() == nil && len(link.Destination) == 0 && len(link.Title) == 0
}

// readingUnguardedHTML is a read of parseMarkdown that keeps in unguarded the html nodes the parse
// read with no empty link before them (unguardedHTMLNodes).
func readingUnguardedHTML(unguarded *map[*Node]bool) func(*Node, ast.Node, []byte, int, markdownOffsets) {
	return func(_ *Node, root ast.Node, _ []byte, _ int, _ markdownOffsets) {
		*unguarded = unguardedHTMLNodes(root)
	}
}

// recordUnguardedBlocks records the block id of each paragraph and heading of doc whose first
// child is one of unguarded. Every block of a write's parse carries an id by then (EnsureBlockIDs),
// which the splice, the settlement and the written tree (asWritten) copy with the block, so the
// checks find the block by it wherever the write lands it.
func (b *WriteBudget) recordUnguardedBlocks(doc *Node, unguarded map[*Node]bool) {
	if len(unguarded) == 0 {
		return
	}
	Walk(doc, func(node *Node) bool {
		if (node.Type == "paragraph" || node.Type == "heading") && len(node.Children) > 0 && unguarded[node.Children[0]] {
			if b.unguardedBlocks == nil {
				b.unguardedBlocks = map[string]bool{}
			}
			b.unguardedBlocks[node.ID()] = true
		}
		return true
	})
}

// RenamedBlock follows a block a write parsed that takes another id after the parse (docs'
// carryReplacedBlockIDs), so that it stays unguarded under to where it was unguarded under from.
func (b *WriteBudget) RenamedBlock(from, to string) {
	if b == nil || !b.unguardedBlocks[from] {
		return
	}
	delete(b.unguardedBlocks, from)
	b.unguardedBlocks[to] = true
}

// withholdsGuard reports whether doc, written with no empty link before the first html node of its
// unguarded paragraphs and headings, is written otherwise than it is: whether a check of the write
// reads that writing back too. A render that fails reports true, so the reading that follows
// answers the failure.
func (b *WriteBudget) withholdsGuard(doc *Node, spanCells int) bool {
	if b == nil || len(b.unguardedBlocks) == 0 {
		return false
	}
	r, err := renderDocument(doc, spanCells, false, false, b.unguardedBlocks)
	return err != nil || r.withheldGuard
}

// ReadBackUnguardedBlock is the parser's refusal of block, a document-level block a write changed,
// read back alone (ReadBackBlock's readBlockAlone) as it is written with no empty link before the
// first html node of the write's unguarded paragraphs and headings, or nil where that writing is the
// one ReadBackBlock reads. A check that reads each block a write changed alone (docs'
// refuseUnreadableReplacement) reads the blocks after the write so too, once they read back as they
// are written, and gives the cause the parser names; it reads the blocks before the write as they
// are written.
func (b *WriteBudget) ReadBackUnguardedBlock(block *Node) error {
	if b == nil || len(b.unguardedBlocks) == 0 {
		return nil
	}
	alone := readAlone(block)
	r, err := renderDocument(alone, 0, true, false, b.unguardedBlocks)
	if err != nil || !r.withheldGuard {
		return nil
	}
	if _, err := ParseRendering(r.b.String()); err != nil {
		return renderedNesting(block, err)
	}
	return nil
}

// writtenMisread is newMisread of before and after, and, where that finds none and written's
// unguarded blocks are written otherwise with no empty link (withholdsGuard), newMisread of after in
// that writing against before as it is written.
func writtenMisread(before, after *Node, spanCells int, written *WriteBudget) (misread, error) {
	found, err := newMisread(before, after, spanCells, nil)
	if err != nil || found.reason != "" || !written.withholdsGuard(after, spanCells) {
		return found, err
	}
	return newMisread(before, after, spanCells, written.unguardedBlocks)
}
