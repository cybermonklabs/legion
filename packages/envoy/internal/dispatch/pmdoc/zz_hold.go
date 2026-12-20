package pmdoc

// Scratch for INFRA-7437's after-H timing (spec v8): what a write stores once it reaches the hold
// bound H. It is never merged.

import (
	"os"
	"strconv"
	"sync/atomic"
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
// decided once on that rendering (writeDocument), then one whole reading in both parses
// (zzHoldReading), with no reading of any block alone. Where that reading is refused, a pass takes
// candidates to their last rung, writes the whole document again and reads it again; where that is
// still refused, a second pass takes every candidate node there and reads it once more. So the
// worst case is two passes and three whole readings. Each pass here takes every candidate of the
// document to its last rung, which bounds from above the first pass, which takes only the refused
// top-level blocks' candidates there. refused plants that many passes (at most two) whatever the
// readings give. Its tree is the write's parse of the stored bytes, which an upload's answer and
// the history it seeds hold; a settlement keeps the written tree in the room in its place.
func ZZHoldSpelling(tree *Node, refused int) (DocumentSpelling, error) {
	r, err := writeDocument(tree, maxSpanCells, false, renderSpelled, &spellRungs{})
	if err != nil {
		return DocumentSpelling{}, err
	}
	markdown, offsets := r.b.String(), r.blockOffsets
	read, err := zzHoldReading(markdown)
	passes := 0
	for passes < 2 && (err != nil || passes < refused) {
		passes++
		s := newDocumentSpeller(tree, maxSpanCells, false)
		for _, b := range s.blocks {
			if b == nil {
				continue
			}
			for _, n := range b.nodes {
				n.at = len(n.ladder) - 1
			}
			b.build()
			// Read nothing: spellAt writes the block at these rungs and returns (one render).
			b.reading.done = true
		}
		again, _, werr := s.write()
		if werr != nil {
			return DocumentSpelling{}, werr
		}
		markdown, offsets = again.b.String(), again.blockOffsets
		read, err = zzHoldReading(markdown)
	}
	zzHoldPasses.Add(uint64(passes))
	if err != nil {
		return DocumentSpelling{}, err
	}
	return DocumentSpelling{Tree: read, Rendered: true, Markdown: markdown, Offsets: offsets, Fits: len(markdown) <= MaxDocumentBytes,
		ReadBack: WrittenReadBack{Markdown: markdown, Tree: read}}, nil
}

// zzHoldReading is one whole reading of markdown in both parses, the browser editor's and the
// write's, refused where either refuses; its tree is the write's. The write's parse is taken
// without ParseForWrite's read-back (withWrittenReadBack), which renders the parsed tree with the
// whole search again.
func zzHoldReading(markdown string) (*Node, error) {
	if _, err := ParseRendering(markdown); err != nil {
		return nil, err
	}
	return parseForWrite(markdown, nil, NewWriteBudget())
}

// zzHoldPasses counts the fallback passes ZZHoldSpelling made, planted and needed.
var zzHoldPasses atomic.Uint64

// ZZHoldPasses returns zzHoldPasses and sets it to 0.
func ZZHoldPasses() uint64 { return zzHoldPasses.Swap(0) }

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
