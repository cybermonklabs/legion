package pmdoc

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// spelledWith is Spell of tree within room, with the speller that spelled it and the top-level
// blocks that read back on their own but not in the document's whole reading; the speller is nil
// where tree holds no candidate, which Spell renders nothing for.
func spelledWith(t testing.TB, tree *Node, room int) (DocumentSpelling, *documentSpeller, []int) {
	t.Helper()
	valid, err := ValidateDocument(tree, "test")
	if err != nil {
		t.Fatal(err)
	}
	if !holdsCandidate(tree) {
		spelling, err := Spell(valid, room)
		if err != nil {
			t.Fatal(err)
		}
		return spelling, nil, nil
	}
	s, err := spellWithinRoom(valid.Node(), room)
	if err != nil {
		t.Fatal(err)
	}
	spelling, missed, err := s.spelling(true)
	if err != nil {
		t.Fatal(err)
	}
	return spelling, s, missed
}

// requireNoListedSpellingReadsBack checks each lossy node's earlier rungs with the other nodes as
// stored. Faithful reference titles need not return to raw spelling outside the byte bound.
func requireNoListedSpellingReadsBack(t testing.TB, s *documentSpeller) {
	t.Helper()
	if s == nil {
		return
	}
	for index, b := range s.blocks {
		if b == nil || b.removed || !b.reading.readsBack {
			continue
		}
		r, _, err := s.write(false)
		if err != nil {
			t.Fatal(err)
		}
		top := r.tops[s.rendered[index]]
		stored := r.b.String()[top.from:top.to]
		for _, n := range b.nodes {
			final := n.at
			if n.bound || n.faithful() {
				continue
			}
			for at := range final {
				n.at = at
				b.build()
				if !b.removed {
					r, _, err := s.write(false)
					if err != nil {
						t.Fatal(err)
					}
					top := r.tops[s.rendered[index]]
					if r.b.String()[top.from:top.to] == stored {
						continue
					}
					verdict, err := b.check(r.b.String()[top.from:top.to], s.rendered[index] == 0, index == len(s.blocks)-1, s.notes)
					if err != nil {
						t.Fatal(err)
					}
					if verdict.readsBack {
						t.Fatalf("block %d: the %s node stored at rung %v reads back at its rung %v, written %q", index, n.kind.writer(), n.ladder[final], n.ladder[at], r.b.String()[top.from:top.to])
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

// A room's edit in a block holding a candidate splices it in place, near the byte bound, and writes
// what a whole render writes; the same edit in a block holding none is timed beside it. The splice's
// work is bounded in TestSpellAndSpliceKeepTheirByteWorkBudget.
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

// A node a line between its line feeds of which no paragraph keeps - spaces and tabs alone, or a
// typed block's opening - takes its lossy rung untried, and a node whose later line opens a block
// only where written bare is still tried: an HTML value on the line a hard break opens has such a
// line written four columns in (writeInlineHTML), so it is stored as written. In each row no lossy
// node has a listed spelling that reads back.
func TestOnlyALineNoParagraphKeepsLeavesANodeUntried(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		line      string
		spellable bool
	}{{"# x", true}, {"- x", true}, {"```", true}, {"<div>", true}, {":::x{#a}", false}, {" \t", false}, {"", false}} {
		for writer, node := range map[string]*Node{"html": roundTripHTML("<span title=\"a\n" + row.line + "\n\">"), "code": roundTripCode("a\n" + row.line + "\nb")} {
			tree := roundTripDoc(roundTripParagraph(roundTripText("see"), seededHardBreak(), node, roundTripText(" after")))
			t.Run(writer+"/"+row.line, func(t *testing.T) {
				t.Parallel()
				spelling, s, missed := spelledWith(t, tree, 0)
				requireReadsBack(t, spelling.Markdown, spelling.Tree)
				if len(missed) != 0 {
					t.Fatalf("Spell() read the blocks %v back on their own but otherwise in %q", missed, spelling.Markdown)
				}
				requireNoListedSpellingReadsBack(t, s)
				if writer == "html" && row.spellable && len(spelling.Losses) != 0 {
					t.Fatalf("Spell() lost %v of an HTML value whose later line a paragraph keeps four columns in, writing %q", spelling.Losses, spelling.Markdown)
				}
			})
		}
	}
}
