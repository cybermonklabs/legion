package pmdoc

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// requireNoListedSpellingReadsBack fails where a node spelling stores lossy, not for the bound,
// has a faithful rung on its ladder that, rendered in place in spelling's document, every other
// node at its rung, reads back in both whole parses: Spell stores a node lossy only where no
// faithful spelling of it reads back.
func requireNoListedSpellingReadsBack(t testing.TB, tree *Node, spelling DocumentSpelling) {
	t.Helper()
	if !spelling.Rendered {
		return
	}
	s := newDocumentSpeller(tree, maxSpanCells, false)
	for index, b := range spelling.blocks {
		if b == nil {
			continue
		}
		for node, n := range b.nodes {
			s.blocks[index].nodes[node].at, s.blocks[index].nodes[node].bound = n.at, n.bound
		}
		s.blocks[index].build()
	}
	for index, b := range s.blocks {
		if b == nil {
			continue
		}
		for _, n := range b.nodes {
			final, lost := n.at, n.shapes()
			if n.bound || len(lost) == 0 {
				continue
			}
			for at, faithful := range n.ladder[:final] {
				if faithful >= rungNearest {
					continue
				}
				n.at = at
				b.build()
				if !b.removed {
					if err := s.render(); err != nil {
						t.Fatal(err)
					}
					markdown := s.r.b.String()
					reading, err := s.readWhole(markdown)
					if err != nil {
						t.Fatal(err)
					}
					if readsBack, _, _ := reading.block(s.rendered[index]); readsBack {
						t.Fatalf("block %d: the %s node stored lost as %v reads back at its faithful rung %d, written %q", index, n.kind.writer(), lost, faithful, markdown)
					}
				}
			}
			n.at = final
			b.build()
		}
	}
}

// requireSpelledAsTheWholeRender fails unless, for each top-level block of doc, a splice that
// renders that block again, in place, writes what a whole render of doc writes, byte for byte, and
// reports how many of the blocks it spliced held a candidate.
func requireSpelledAsTheWholeRender(t *testing.T, name string, doc *Node) int {
	t.Helper()
	whole, wholeOffsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	spliced := 0
	for index, block := range doc.Children {
		var runs []BlockRun
		if index > 0 {
			runs = AppendBlockRun(runs, BlockKept, index)
		}
		runs = AppendBlockRun(runs, BlockChanged, 1)
		if rest := len(doc.Children) - index - 1; rest > 0 {
			runs = AppendBlockRun(runs, BlockKept, rest)
		}
		got, gotOffsets, _, ok := layout.Splice(whole, wholeOffsets, runs, func(at int) (*Node, error) { return doc.Children[at], nil })
		if !ok {
			continue
		}
		if got != whole {
			t.Fatalf("%s: the splice of block %d writes %q, want the whole render's %q", name, index, got, whole)
		}
		if len(gotOffsets) != len(wholeOffsets) {
			t.Fatalf("%s: the splice of block %d answers %d offsets, want the whole render's %d", name, index, len(gotOffsets), len(wholeOffsets))
		}
		if holdsCandidate(block) {
			spliced++
		}
	}
	return spliced
}

// A block spliced in place (Layout.Splice) is spelled as the whole render spells it: each block's
// rungs are a function of that block alone.
func TestASplicedBlockIsSpelledAsTheWholeRenderSpellsIt(t *testing.T) {
	t.Parallel()
	spliced := 0
	for _, seeded := range seededTrees(t) {
		doc := &Node{Type: "doc", Children: slices.Clone(seeded.tree.Children)}
		if len(doc.Children) < 2 {
			doc.Children = append(doc.Children, roundTripParagraph(roundTripText("after")))
		}
		EnsureBlockIDs(doc)
		if doc.Validate() != nil {
			continue
		}
		spliced += requireSpelledAsTheWholeRender(t, seeded.name, doc)
	}
	rows := map[string]*Node{
		"a title that takes its references, before a paragraph":        roundTripDoc(roundTripParagraph(roundTripText("see "), roundTripLink("x", "a\n<span>\n+ b")), roundTripParagraph(roundTripText("after"))),
		"a code span that takes a short delimiter, between paragraphs": roundTripDoc(roundTripParagraph(roundTripText("before")), roundTripParagraph(roundTripCode("&\n``")), roundTripParagraph(roundTripText("after"))),
		"a list item opening with code":                                roundTripDoc(roundTripParagraph(roundTripText("before")), roundTripItem(roundTripParagraph(roundTripCode("a``b"), roundTripText(" c")))),
		"an HTML value in its nearest spelling":                        roundTripDoc(roundTripParagraph(roundTripText("before")), roundTripParagraph(roundTripHTML("~~~")), roundTripParagraph(roundTripText("after"))),
	}
	for name, doc := range rows {
		EnsureBlockIDs(doc)
		spliced += requireSpelledAsTheWholeRender(t, name, doc)
	}
	if spliced == 0 {
		t.Fatal("no block holding a candidate was spliced: the splice declined every one")
	}
}

// A room's edit in a block holding a candidate splices it in place, near the byte bound, and costs
// a few renders and readings of that block alone; the same edit in a block holding none is timed
// beside it.
func TestARoomEditInABlockHoldingACandidateSplices(t *testing.T) {
	t.Parallel()
	edit := func(code string) time.Duration {
		filler := strings.Repeat("filler text ", 40)
		item := func(text string) *Node {
			return roundTripItem(roundTripParagraph(roundTripCode(code), roundTripText(text)))
		}
		var blocks []*Node
		for len(blocks) < 2000 {
			blocks = append(blocks, roundTripParagraph(roundTripText(filler)))
		}
		blocks = append(blocks, item(" before"))
		before := roundTripDoc(blocks...)
		EnsureBlockIDs(before)
		markdown, offsets, layout, err := RenderWithLayout(before)
		if err != nil {
			t.Fatal(err)
		}
		if len(markdown) > MaxDocumentBytes || len(markdown) < MaxDocumentBytes*9/10 {
			t.Fatalf("the document is %d bytes, want near %d", len(markdown), MaxDocumentBytes)
		}
		after := &Node{Type: "doc", Children: slices.Clone(before.Children)}
		changed := item(" after")
		changed.Attrs = before.Children[len(blocks)-1].Attrs
		after.Children[len(blocks)-1] = changed
		runs := []BlockRun{{Edit: BlockKept, Blocks: len(blocks) - 1}, {Edit: BlockChanged, Blocks: 1}}
		started := time.Now()
		got, _, _, ok := layout.Splice(markdown, offsets, runs, func(at int) (*Node, error) { return after.Children[at], nil })
		took := time.Since(started)
		if !ok {
			t.Fatalf("the edit of the item opening with code %q did not splice", code)
		}
		if want, err := Render(after); err != nil || got != want {
			t.Fatalf("the splice writes otherwise than the whole render (%v)", err)
		}
		return took
	}
	candidate, plain := edit("a``b"), edit("ab")
	t.Logf("a room edit of a list item opening with a code span holding a candidate splices in %v, and in %v holding none", candidate, plain)
}
