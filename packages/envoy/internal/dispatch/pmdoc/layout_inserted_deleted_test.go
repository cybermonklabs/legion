package pmdoc

import (
	"fmt"
	"reflect"
	"testing"
)

type blockChange struct {
	kind, name string
	next       *Node
	runs       []BlockRun
}

type blockChanger struct {
	old    *Node
	at     int
	change blockChange
}

func newBlockChanger(old *Node, kind, name string) *blockChanger {
	return &blockChanger{old: old, change: blockChange{kind: kind, name: name, next: &Node{Type: "doc", Attrs: old.Attrs}}}
}

func (c *blockChanger) add(block *Node) {
	c.change.next.Children = append(c.change.next.Children, block)
}

func (c *blockChanger) keep(blocks int) *blockChanger {
	if blocks == 0 {
		return c
	}
	for range blocks {
		c.add(c.old.Children[c.at])
		c.at++
	}
	c.change.runs = AppendBlockRun(c.change.runs, BlockKept, blocks)
	return c
}

func (c *blockChanger) replace(block *Node) *blockChanger {
	c.add(block)
	c.at++
	c.change.runs = AppendBlockRun(c.change.runs, BlockChanged, 1)
	return c
}

func (c *blockChanger) insert(block *Node) *blockChanger {
	c.add(block)
	c.change.runs = AppendBlockRun(c.change.runs, BlockInserted, 1)
	return c
}

func (c *blockChanger) remove() *blockChanger {
	c.at++
	c.change.runs = AppendBlockRun(c.change.runs, BlockDeleted, 1)
	return c
}

func (c *blockChanger) done() blockChange {
	c.keep(len(c.old.Children) - c.at)
	return c.change
}

func edited(block *Node) *Node {
	changed := cloneNode(block)
	texts := collect(changed, func(n *Node) bool { return n.Type == "text" && n.Text != "" })
	if len(texts) == 0 {
		return nil
	}
	texts[len(texts)-1].Text += " edited"
	return changed
}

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

func spliceGuardOf(old *Node, layout *Layout, change blockChange) string {
	next := change.next
	switch {
	case !layout.incremental:
		return "G0: the old render is not one Splice continues"
	case len(next.Children) < 2:
		return "G2: fewer than two blocks"
	case next.Children[0].Type == "hr" && next.Children[1].Type != "hr":
		return "G3: a single rule at the start"
	}
	if !sameLabels(FootnoteDefinitionLabels(asWritten(old)), FootnoteDefinitionLabels(asWritten(next))) {
		return "G4: the footnote label set changed"
	}
	_, _, nextLayout, err := RenderWithLayout(next)
	if err != nil || !nextLayout.incremental {
		return "G2, G3, G6, G7 or G8: the new document's whole render is not one Splice continues"
	}
	return ""
}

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
	body := spanned.Children[1].Children[1]
	cell, ok := body.Children[0].Attrs.Core.(TableCellAttrs)
	if !ok {
		t.Fatalf("the first body cell holds attributes %#v, want a table cell's", body.Children[0].Attrs.Core)
	}
	cell.Colspan = Some(2.0)
	body.Children[0].Attrs.Core = cell
	body.Children = body.Children[:2]
	for _, row := range []struct {
		name    string
		doc     *Node
		spliced bool
	}{
		{name: "a footnote definition deleted beside text shaped like its reference", doc: defined},
		{name: "a table that charged span cells deleted", doc: spanned, spliced: true},
	} {
		markdown, offsets, layout, err := RenderWithLayout(row.doc)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if !layout.incremental {
			t.Fatalf("%s: the old render is not one Splice continues", row.name)
		}
		change := newBlockChanger(row.doc, "deleted", "block 1 deleted").keep(1).remove().done()
		if got := assertSpliceIsWhole(t, row.name, markdown, offsets, layout, change.next, change.runs); got != row.spliced {
			t.Errorf("%s: Splice answered %t, want %t", row.name, got, row.spliced)
		}
		if !row.spliced && spliceGuardOf(row.doc, layout, change) == "" {
			t.Errorf("%s: no guard names the declined case", row.name)
		}
	}
}

func TestSpliceKeepsTwoHorizontalRulesWhenTheOpeningParagraphMoves(t *testing.T) {
	t.Parallel()
	minted := 0
	doc, err := ParseWithBlockIDs("Lead.\n\n***\n\n***\n\nAfter é.\n", func() string {
		minted++
		return fmt.Sprintf("block-%d", minted)
	})
	if err != nil {
		t.Fatal(err)
	}
	lead := doc.Children[0]
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil || len(offsets) == 0 {
		t.Fatalf("render the initial document with offsets, got %v, %v", offsets, err)
	}

	check := func(change blockChange, wantMarkdown string) {
		t.Helper()
		got, gotOffsets, gotLayout, ok := layout.Splice(markdown, offsets, change.runs, func(at int) (*Node, error) {
			return change.next.Children[at], nil
		})
		if !ok {
			t.Fatalf("%s: Splice declined two opening rules", change.name)
		}
		whole, wholeOffsets, wholeLayout, err := RenderWithLayout(change.next)
		if err != nil || got != whole || got != wantMarkdown {
			t.Fatalf("%s: splice %q, whole %q, want %q, error %v", change.name, got, whole, wantMarkdown, err)
		}
		if !reflect.DeepEqual(gotOffsets, wholeOffsets) || !reflect.DeepEqual(gotLayout, wholeLayout) {
			t.Fatalf("%s: splice offsets %v and layout %+v, whole offsets %v and layout %+v", change.name, gotOffsets, gotLayout, wholeOffsets, wholeLayout)
		}
		parsed, err := Parse(got)
		if err != nil || !parsed.Equal(change.next) {
			t.Fatalf("%s: parsing %q did not recover the two rules: %v", change.name, got, err)
		}
		doc, markdown, offsets, layout = change.next, got, gotOffsets, gotLayout
	}

	check(newBlockChanger(doc, "deleted", "drop the paragraph").remove().done(), "***\n\n---\n\nAfter é.\n")
	check(newBlockChanger(doc, "inserted", "restore the paragraph").insert(lead).done(), "Lead.\n\n---\n\n---\n\nAfter é.\n")
	check(newBlockChanger(doc, "deleted", "drop the paragraph again").remove().done(), "***\n\n---\n\nAfter é.\n")
	replacement := &Node{Type: "hr", Attrs: Attrs{BlockID: Some("replacement-rule")}}
	check(newBlockChanger(doc, "changed", "replace the first rule").replace(replacement).done(), "***\n\n---\n\nAfter é.\n")

	dropSecondRule := newBlockChanger(doc, "deleted", "drop the second rule").keep(1).remove().done()
	if _, ok := layout.readChange(dropSecondRule.runs, func(at int) (*Node, error) {
		return dropSecondRule.next.Children[at], nil
	}); ok {
		t.Fatal("Splice prepared an edit that leaves a single opening rule")
	}
	if assertSpliceIsWhole(t, dropSecondRule.name, markdown, offsets, layout, dropSecondRule.next, dropSecondRule.runs) {
		t.Fatal("Splice accepted a single opening rule")
	}
}
