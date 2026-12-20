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
	spelling, missed, err := s.spelling()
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
		r, _, err := s.write()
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
					r, _, err := s.write()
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

// requireTheBoundNeededItsEarliestNode checks the bound's rule within room: it takes nodes from the
// document's end until the rendering fits, so the earliest node it took, back at the rung it stands
// at with no room (unbound, the same tree spelled with none), with every node after it as stored,
// still writes past room. The rule loses more than the fewest where an earlier node saved enough
// for a later one to stand faithful, which it does not undo, so a later node is not checked.
func requireTheBoundNeededItsEarliestNode(t testing.TB, s, unbound *documentSpeller, room int) {
	t.Helper()
	if s == nil {
		return
	}
	for index, b := range s.blocks {
		if b == nil {
			continue
		}
		for at, n := range b.nodes {
			if !n.bound {
				continue
			}
			final := n.at
			n.at = unbound.blocks[index].nodes[at].at
			b.build()
			r, _, err := s.write()
			if err != nil {
				t.Fatal(err)
			}
			if r.b.Len() <= room {
				t.Fatalf("block %d: the bound took its earliest node, a %s at rung %v, though back at rung %v the document is %d bytes, within %d", index, n.kind.writer(), n.ladder[final], n.rung(), r.b.Len(), room)
			}
			n.at = final
			b.build()
			return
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

// A node with a later line that no faithful rung of its writer keeps in its paragraph takes its
// lossy rung untried, and every other node is tried: a code span, and an HTML value off the line a
// hard break opens, whose rungs write each later line as it stands, are untried for a line that
// opens a block or ends the paragraph whatever the line before it; an HTML value on the line a
// hard break opens has such a line written four columns in (writeInlineHTML), so it is untried
// only for spaces and tabs alone or a typed block's opening. A line four columns in, a table's
// delimiter row of another count of cells than the line before, and `2. x` outside a container
// open nothing, so a code span holding one is tried and stored as written. In a list or a quote a
// later line is lazy, where `--` is no setext underline. An HTML value after a code span holding a
// line feed stands on the line a hard break opens once that code span is lossy, so it is tried. An
// HTML value that is not exactly one HTML node of its value read after a text (oneHTMLConstruct)
// is untried wherever it stands, and a tag, a comment or a title over two lines, one node, is
// tried. In each row no lossy node has a listed spelling that reads back.
func TestOnlyALineNoParagraphKeepsLeavesANodeUntried(t *testing.T) {
	t.Parallel()
	onBreak := func(nodes ...*Node) *Node {
		return roundTripParagraph(append(append([]*Node{roundTripText("see"), seededHardBreak()}, nodes...), roundTripText(" after"))...)
	}
	inText := func(node *Node) *Node {
		return roundTripParagraph(roundTripText("a | b "), node, roundTripText(" after"))
	}
	inList := func(paragraph *Node) *Node { return seededBulletList(seededItem(paragraph)) }
	for _, row := range []struct {
		name           string
		block          *Node
		node           int
		untried, lossy bool
	}{
		{"html on a break line/# x", onBreak(roundTripHTML("<span title=\"a\n# x\n\">")), 0, false, false},
		{"html on a break line/- x", onBreak(roundTripHTML("<span title=\"a\n- x\n\">")), 0, false, false},
		{"html on a break line/```", onBreak(roundTripHTML("<span title=\"a\n```\n\">")), 0, false, false},
		{"html on a break line/<div>", onBreak(roundTripHTML("<span title=\"a\n<div>\n\">")), 0, false, false},
		{"html on a break line/:::x{#a}", onBreak(roundTripHTML("<span title=\"a\n:::x{#a}\n\">")), 0, true, true},
		{"html on a break line/spaces", onBreak(roundTripHTML("<span title=\"a\n \t\n\">")), 0, true, true},
		{"html after a lossy code span on a break line/# x", onBreak(roundTripCode("a\n~~~"), roundTripText(" "), roundTripHTML("<span title=\"a\n# x\n\">")), 1, false, true},
		{"html in text/# x", inText(roundTripHTML("<span title=\"a\n# x\n\">")), 0, true, true},
		{"html in a list item/--", inList(inText(roundTripHTML("<span title=\"a\n--\n\">"))), 0, false, false},
		{"html in a quote/--", seededQuote(inText(roundTripHTML("<span title=\"a\n--\n\">"))), 0, false, false},
		{"code in a quote/--", seededQuote(inText(roundTripCode("a\n--\nb"))), 0, false, false},
		{"html one construct in text/a tag over two lines", inText(roundTripHTML("<a\nhref=\"x\">")), 0, false, false},
		{"html one construct in text/a comment over two lines", inText(roundTripHTML("<!-- a\nb -->")), 0, false, false},
		{"html one construct in text/a title over two lines", inText(roundTripHTML("<span title=\"a\nb\">")), 0, false, false},
		{"html one construct on a break line/a tag over two lines", onBreak(roundTripHTML("<a\nhref=\"x\">")), 0, false, false},
		{"html one construct on a break line/a comment over two lines", onBreak(roundTripHTML("<!-- a\nb -->")), 0, false, false},
		{"html one construct on a break line/a title over two lines", onBreak(roundTripHTML("<span title=\"a\nb\">")), 0, false, false},
		{"html not one construct/two tags over two lines", inText(roundTripHTML("<b>\n</b>")), 0, true, true},
		{"html not one construct/two tags and a text", inText(roundTripHTML("<b>x</b>")), 0, true, true},
		{"html not one construct/an unclosed comment", inText(roundTripHTML("<!-- a")), 0, true, true},
		{"code/# x", inText(roundTripCode("a\n# x\nb")), 0, true, true},
		{"code/- x", inText(roundTripCode("a\n- x\nb")), 0, true, true},
		{"code/```", inText(roundTripCode("a\n```\nb")), 0, true, true},
		{"code/<div>", inText(roundTripCode("a\n<div>\nb")), 0, true, true},
		{"code/:::x{#a}", inText(roundTripCode("a\n:::x{#a}\nb")), 0, true, true},
		{"code/spaces", inText(roundTripCode("a\n \t\nb")), 0, true, true},
		{"code/its last line a fence", inText(roundTripCode("a\n~~~")), 0, true, true},
		{"code/four columns in", inText(roundTripCode("a\n    ~~~\nb")), 0, false, false},
		{"code/a delimiter row of one cell", inText(roundTripCode("x\n|-|\ny")), 0, false, false},
		{"code/2. x", inText(roundTripCode("a\n2. x\nb")), 0, false, false},
		{"code/2. x on a break line", onBreak(roundTripCode("a\n2. x\nb")), 0, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			spelling, s, missed := spelledWith(t, roundTripDoc(row.block), 0)
			requireReadsBack(t, spelling.Markdown, spelling.Tree)
			if len(missed) != 0 {
				t.Fatalf("Spell() read the blocks %v back on their own but otherwise in %q", missed, spelling.Markdown)
			}
			requireNoListedSpellingReadsBack(t, s)
			if n := s.blocks[0].nodes[row.node]; n.untried != row.untried || n.faithful() == row.untried {
				t.Fatalf("the node is untried %v and faithful %v, want untried %v", n.untried, n.faithful(), row.untried)
			}
			if lossy := len(spelling.Losses) != 0; lossy != row.lossy {
				t.Fatalf("Spell() lost %v writing %q, want a loss %v", spelling.Losses, spelling.Markdown, row.lossy)
			}
		})
	}
}
