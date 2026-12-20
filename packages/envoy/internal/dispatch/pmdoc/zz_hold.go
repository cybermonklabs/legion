package pmdoc

// Scratch for INFRA-7437's after-H timing (spec v8): what a write stores once it reaches the hold
// bound H. It is never merged.

import (
	"os"
	"strconv"
)

// ZZHoldRefusals is the planted refusals of ZZ_HOLD, -1 where the variable is unset: the write
// spells as the head does.
func ZZHoldRefusals() int {
	refusals, err := strconv.Atoi(os.Getenv("ZZ_HOLD"))
	if err != nil {
		return -1
	}
	return refusals
}

// ZZHoldSpelling is what a write stores at H: tree's first choice, each empty code block's form
// decided once on that rendering (writeDocument), read once (ParseRendering), with no reading of
// any block and no fallback (each near-bound document's first choice fits). refused plants that
// many refusals of the reading: each takes every candidate of the document to its last rung,
// writes the whole document again and reads it again, which bounds from above a pass that takes
// only the refused blocks' candidates there. Its tree is the parse of the stored bytes.
func ZZHoldSpelling(tree *Node, refused int) (DocumentSpelling, error) {
	r, err := writeDocument(tree, maxSpanCells, false, renderSpelled, &spellRungs{})
	if err != nil {
		return DocumentSpelling{}, err
	}
	markdown, offsets := r.b.String(), r.blockOffsets
	read, err := ParseRendering(markdown)
	for range refused {
		s := newDocumentSpeller(tree, maxSpanCells, false)
		for _, b := range s.blocks {
			if b == nil {
				continue
			}
			for _, n := range b.nodes {
				n.at = len(n.ladder) - 1
			}
			b.build()
		}
		again, _, werr := s.write()
		if werr != nil {
			return DocumentSpelling{}, werr
		}
		read, err = ParseRendering(again.b.String())
	}
	if err != nil {
		return DocumentSpelling{}, err
	}
	return DocumentSpelling{Tree: read, Rendered: true, Markdown: markdown, Offsets: offsets, Fits: len(markdown) <= MaxDocumentBytes,
		UnboundBytes: len(markdown), ReadBack: WrittenReadBack{Markdown: markdown, Tree: read}}, nil
}

// zzBlankEmptyCode is a blank empty code block: an empty code block in a typed block in a spread
// list item, which the renderer writes with a line between its fences and whose form a document
// decides once (writeDocument's empty-code decision).
func zzBlankEmptyCode() *Node {
	code := &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}}
	callout := &Node{Type: "callout", Attrs: Attrs{Block: BlockValues{"kind": "note", "title": ""}}, Children: []*Node{code}}
	item := &Node{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Checked: Null[bool](), Label: Some("•"), ListType: Some("bullet"), Spread: Some(true)}},
		Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "item"}}}, callout}}
	return &Node{Type: "bullet_list", Attrs: Attrs{Core: BulletListAttrs{Spread: Some(false)}}, Children: []*Node{item}}
}
