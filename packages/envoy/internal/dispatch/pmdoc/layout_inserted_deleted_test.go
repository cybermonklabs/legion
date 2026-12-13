package pmdoc

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// blockChange is a change to a document's top-level blocks, of a kind the test tallies, with the
// runs Layout.Splice reads it as and what spliceGuardOf reads of it: for each new block the old
// block it keeps or changes, -1 for one inserted, whether it changed, and each old block deleted.
type blockChange struct {
	kind, name string
	next       *Node
	runs       []BlockRun
	from       []int
	changed    []bool
	deleted    []int
}

// blockChanger makes a blockChange to old one step at a time, in document order: at is the next old
// block the change has not taken.
type blockChanger struct {
	old    *Node
	at     int
	change blockChange
}

func newBlockChanger(old *Node, kind, name string) *blockChanger {
	return &blockChanger{old: old, change: blockChange{kind: kind, name: name, next: &Node{Type: "doc", Attrs: old.Attrs}}}
}

func (c *blockChanger) add(block *Node, from int, changed bool) {
	c.change.next.Children = append(c.change.next.Children, block)
	c.change.from = append(c.change.from, from)
	c.change.changed = append(c.change.changed, changed)
}

// keep keeps the next blocks old blocks.
func (c *blockChanger) keep(blocks int) *blockChanger {
	if blocks == 0 {
		return c
	}
	for range blocks {
		c.add(c.old.Children[c.at], c.at, false)
		c.at++
	}
	c.change.runs = AppendBlockRun(c.change.runs, BlockKept, blocks)
	return c
}

// replace changes the next old block into block.
func (c *blockChanger) replace(block *Node) *blockChanger {
	c.add(block, c.at, true)
	c.at++
	c.change.runs = AppendBlockRun(c.change.runs, BlockChanged, 1)
	return c
}

// insert inserts block before the next old block.
func (c *blockChanger) insert(block *Node) *blockChanger {
	c.add(block, -1, true)
	c.change.runs = AppendBlockRun(c.change.runs, BlockInserted, 1)
	return c
}

// remove deletes the next old block.
func (c *blockChanger) remove() *blockChanger {
	c.change.deleted = append(c.change.deleted, c.at)
	c.at++
	c.change.runs = AppendBlockRun(c.change.runs, BlockDeleted, 1)
	return c
}

// done keeps every old block left.
func (c *blockChanger) done() blockChange {
	c.keep(len(c.old.Children) - c.at)
	return c.change
}

// edited is block with " edited" appended to its last text, or nil where it holds no text.
func edited(block *Node) *Node {
	changed := cloneNode(block)
	texts := collect(changed, func(n *Node) bool { return n.Type == "text" && n.Text != "" })
	if len(texts) == 0 {
		return nil
	}
	texts[len(texts)-1].Text += " edited"
	return changed
}

// insertedBlocks are the blocks the test inserts into doc, each identified, so the offsets a
// splice answers include theirs: a paragraph whose text is shaped like a reference to each footnote
// label doc defines, which escapes only where the splice reads the labels the whole render reads; a
// bullet list and an ordered list, which take the other marker beside a list of their kind; and a
// callout, a typed block whose offsets carry its attributes.
func insertedBlocks(t *testing.T, doc *Node, mint func() string) []*Node {
	t.Helper()
	text := "Inserted text naming [^x]"
	for _, definition := range collect(doc, func(n *Node) bool { return n.Type == "footnote_definition" }) {
		footnote, _ := definition.Attrs.Core.(FootnoteAttrs)
		if label, ok := footnote.Label.Get(); ok {
			text += " and [^" + label + "]"
		}
	}
	blocks := []*Node{{Type: "paragraph", Attrs: Attrs{BlockID: Some(mint())}, Children: []*Node{{Type: "text", Text: text}}}}
	for _, markdown := range []string{"- inserted item\n", "1. inserted item\n", ":::callout{kind=\"note\" title=\"Inserted\"}\nInserted body.\n:::\n"} {
		parsed, err := ParseWithBlockIDs(markdown, mint)
		if err != nil || len(parsed.Children) != 1 {
			t.Fatalf("parse the inserted block %q: %v", markdown, err)
		}
		blocks = append(blocks, parsed.Children[0])
	}
	return blocks
}

// blockChangesOf is every change the test splices into doc: each block changed, each inserted
// block before, between and after doc's blocks, each block deleted, a block moved to the end, and
// one change that inserts, deletes and changes at once.
func blockChangesOf(t *testing.T, doc *Node, mint func() string) []blockChange {
	t.Helper()
	blocks := len(doc.Children)
	var changes []blockChange
	for index, block := range doc.Children {
		if changed := edited(block); changed != nil {
			changes = append(changes, newBlockChanger(doc, "changed", fmt.Sprintf("block %d changed", index)).keep(index).replace(changed).done())
		}
	}
	for kind, inserted := range insertedBlocks(t, doc, mint) {
		for at := 0; at <= blocks; at++ {
			changes = append(changes, newBlockChanger(doc, "inserted", fmt.Sprintf("inserted block %d at %d", kind, at)).keep(at).insert(inserted).done())
		}
	}
	for index := range doc.Children {
		changes = append(changes, newBlockChanger(doc, "deleted", fmt.Sprintf("block %d deleted", index)).keep(index).remove().done())
	}
	if blocks >= 2 {
		changes = append(changes, newBlockChanger(doc, "moved", "block 0 moved to the end").remove().keep(blocks-1).insert(cloneNode(doc.Children[0])).done())
	}
	if blocks >= 3 {
		if changed := edited(doc.Children[blocks-1]); changed != nil {
			paragraph := insertedBlocks(t, doc, mint)[0]
			changes = append(changes, newBlockChanger(doc, "all three", "inserted, deleted and changed").insert(paragraph).keep(1).remove().keep(blocks-3).replace(changed).done())
		}
	}
	return changes
}

// spliceGuardOf names the guard of Layout.Splice that covers change, a change to old whose whole
// rendering layout records, or "" where none does. It reads the documents themselves, not what
// Splice reads of them: the whole render of the old document, with the bytes each kept block
// starts with, which blocks hold a footnote definition, the list markers of each whole document
// (otherListMarkers over it as written), and the whole render of the new document, with the blocks
// whose tables that render records as charging span cells.
func spliceGuardOf(old *Node, layout *Layout, change blockChange) string {
	next := change.next
	switch {
	case !layout.incremental:
		return "G0: the old render is not one Splice continues"
	case len(next.Children) < 2:
		return "G2: fewer than two blocks"
	case next.Children[0].Type == "hr":
		return "G3: a rule first"
	}
	if oldMarkdown, _, _, err := RenderWithLayout(old); err == nil {
		for index, from := range change.from {
			if from < 0 || change.changed[index] || (index == 0) == (from == 0) {
				continue
			}
			// A U+FEFF of the text that starts the kept block is written as a reference in the first
			// place and as itself elsewhere.
			marks := []string{text.ByteOrderMark}
			if from == 0 {
				marks = leadingMarkReferences
			}
			for _, mark := range marks {
				if strings.HasPrefix(oldMarkdown[layout.start(from):], mark) {
					return "G10: a kept block starting with a content U+FEFF moved to or from the first place"
				}
			}
		}
	}
	holdsDefinition := func(block *Node) bool {
		return len(collect(block, func(n *Node) bool { return n.Type == "footnote_definition" })) > 0
	}
	gone := slices.Clone(change.deleted)
	for index, from := range change.from {
		if change.changed[index] {
			if holdsDefinition(next.Children[index]) {
				return "G4: a footnote definition rendered"
			}
			if from >= 0 {
				gone = append(gone, from)
			}
		}
	}
	for _, index := range gone {
		if holdsDefinition(old.Children[index]) {
			return "G4: a footnote definition changed or deleted"
		}
		if layout.flags[index]&blockChargesSpanCells != 0 {
			return "G6: a block that charged span cells changed or deleted"
		}
	}
	oldWritten, nextWritten := asWritten(old).Children, asWritten(next).Children
	oldOther, nextOther := otherListMarkers(oldWritten), otherListMarkers(nextWritten)
	for index, from := range change.from {
		if from < 0 {
			continue
		}
		if change.changed[index] && markerClass(nextWritten[index]) != markerClass(oldWritten[from]) {
			return "G5: a changed block's marker class"
		}
		if nextOther[index] != oldOther[from] {
			return "G5: a block's other-list-marker flag"
		}
	}
	_, _, nextLayout, err := RenderWithLayout(next)
	if err == nil {
		for index, from := range change.from {
			if from < 0 && nextLayout.flags[index]&blockChargesSpanCells != 0 {
				return "G6: an inserted block that charges span cells"
			}
		}
	}
	if err != nil || !nextLayout.incremental {
		return "G2, G3, G6, G7 or G8: the new document's whole render is not one Splice continues"
	}
	return ""
}

// TestSpliceOfInsertedAndDeletedBlocksEqualsTheWholeRender splices changes that insert and delete
// top-level blocks into the rendering of every document of testdata/corpus: each block changed, a
// block inserted before, between and after its blocks, each block deleted, a block moved, and a
// change that inserts, deletes and changes at once (blockChangesOf). Layout.Splice answers the
// markdown, the layout and the block offsets RenderWithLayout answers for the new document
// (assertSpliceIsWhole), or declines, and it declines only where one of its guards names the case
// (spliceGuardOf).
func TestSpliceOfInsertedAndDeletedBlocksEqualsTheWholeRender(t *testing.T) {
	t.Parallel()
	minted := 0
	mint := func() string {
		minted++
		return fmt.Sprintf("inserted-%d", minted)
	}
	tally := newSpliceTally()
	declined := map[string]int{}
	for _, corpus := range corpusMarkdown(t) {
		doc, err := Parse(corpus.markdown)
		if err != nil {
			t.Fatalf("%s: %v", corpus.name, err)
		}
		markdown, offsets, layout, err := RenderWithLayout(doc)
		if err != nil {
			t.Fatalf("%s: %v", corpus.name, err)
		}
		tally.countDocument()
		for _, change := range blockChangesOf(t, doc, mint) {
			name := corpus.name + ": " + change.name
			ok := assertSpliceIsWhole(t, name, markdown, offsets, layout, change.next, change.runs)
			tally.count(change.kind, false, ok)
			if ok {
				continue
			}
			guard := spliceGuardOf(doc, layout, change)
			if guard == "" {
				t.Errorf("%s: Splice of %v declined, and no guard names the case", name, change.runs)
				continue
			}
			declined[guard]++
		}
	}
	tally.log(t, "inserted and deleted")
	t.Logf("declined by guard: %v", declined)
	for _, kind := range []string{"changed", "inserted", "deleted", "moved", "all three"} {
		if counts := tally.byKind[kind]; counts[1] == 0 {
			t.Errorf("no change of kind %q spliced: %+v", kind, counts)
		}
	}
}

// TestSpliceDeclinesADeletionThatChangesAKeptBlockOrTheSpanTotal deletes a block whose deletion
// changes what a whole render of the new document writes or records outside that block: the
// definition of a footnote label, beside a kept paragraph whose text is shaped like a reference to
// it, which the whole render then writes unescaped; and a table that charged span cells, whose
// charge the whole render then no longer records. The corpus holds neither shape, so
// TestSpliceOfInsertedAndDeletedBlocksEqualsTheWholeRender passes with the deleted-block half of G4
// or of G6 taken away. Splice declines each, and spliceGuardOf names the guard.
func TestSpliceDeclinesADeletionThatChangesAKeptBlockOrTheSpanTotal(t *testing.T) {
	t.Parallel()
	defined, err := Parse("Text shaped like \\[^a] here.\n\n[^a]: Note.\n\nAnother paragraph.\n")
	if err != nil {
		t.Fatal(err)
	}
	spanned, err := Parse("First paragraph.\n\n| a | b | c |\n| --- | --- | --- |\n| d | e | f |\n\nLast paragraph.\n")
	if err != nil {
		t.Fatal(err)
	}
	// Markdown carries no span: the first body cell spans two columns, as a table pasted from HTML
	// holds.
	body := spanned.Children[1].Children[1]
	cell, ok := body.Children[0].Attrs.Core.(TableCellAttrs)
	if !ok {
		t.Fatalf("the first body cell holds attributes %#v, want a table cell's", body.Children[0].Attrs.Core)
	}
	cell.Colspan = Some(2.0)
	body.Children[0].Attrs.Core = cell
	body.Children = body.Children[:2]
	for _, row := range []struct {
		name, guard string
		doc         *Node
	}{
		{name: "a footnote definition deleted beside text shaped like its reference", guard: "G4: a footnote definition changed or deleted", doc: defined},
		{name: "a table that charged span cells deleted", guard: "G6: a block that charged span cells changed or deleted", doc: spanned},
	} {
		markdown, offsets, layout, err := RenderWithLayout(row.doc)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if !layout.incremental {
			t.Fatalf("%s: the old render is not one Splice continues", row.name)
		}
		change := newBlockChanger(row.doc, "deleted", "block 1 deleted").keep(1).remove().done()
		if assertSpliceIsWhole(t, row.name, markdown, offsets, layout, change.next, change.runs) {
			t.Errorf("%s: Splice of %v answered a rendering, want it to decline (%s)", row.name, change.runs, row.guard)
		}
		if guard := spliceGuardOf(row.doc, layout, change); guard != row.guard {
			t.Errorf("%s: the guard that names the case is %q, want %q", row.name, guard, row.guard)
		}
	}
}

// TestSpliceDeclinesMovingAFormulaDocumentsLeadingMark moves a paragraph that opens with a U+FEFF
// of its text into the first place of a document holding a formula, or out of it. There the
// renderer writes that character as the decimal reference flankFirst writes, and as itself
// elsewhere, so the corpus, which a build reading no math parses without a formula, holds no such
// case. Splice declines each, and spliceGuardOf names G10.
func TestSpliceDeclinesMovingAFormulaDocumentsLeadingMark(t *testing.T) {
	inserted := &Node{Type: "paragraph", Attrs: Attrs{BlockID: Some("inserted")}, Children: []*Node{{Type: "text", Text: "c"}}}
	for _, row := range []struct {
		name, markdown string
		change         func(*Node) blockChange
	}{
		{
			name: "a paragraph inserted before the leading U+FEFF", markdown: "&#65279;a\n\n$x$\n",
			change: func(doc *Node) blockChange {
				return newBlockChanger(doc, "inserted", "inserted first").insert(inserted).done()
			},
		},
		{
			name: "the first block deleted before a paragraph opening with U+FEFF", markdown: "c\n\n\uFEFFa\n\n$x$\n",
			change: func(doc *Node) blockChange {
				return newBlockChanger(doc, "deleted", "first deleted").remove().done()
			},
		},
	} {
		doc, err := ParseRendered(row.markdown, true)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		markdown, offsets, layout, err := RenderWithLayout(doc)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if !layout.incremental {
			t.Fatalf("%s: the old render is not one Splice continues", row.name)
		}
		change := row.change(doc)
		if assertSpliceIsWhole(t, row.name, markdown, offsets, layout, change.next, change.runs) {
			t.Errorf("%s: Splice of %v answered a rendering, want it to decline (G10)", row.name, change.runs)
		}
		if guard := spliceGuardOf(doc, layout, change); !strings.HasPrefix(guard, "G10") {
			t.Errorf("%s: the guard that names the case is %q, want G10", row.name, guard)
		}
	}
}
