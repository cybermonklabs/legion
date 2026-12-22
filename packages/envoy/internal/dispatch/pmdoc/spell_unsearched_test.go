package pmdoc

import (
	"slices"
	"testing"
)

// The unsearched renders read each block they are told to read once, at its first reading, and
// search nothing: the crafted paragraph, which misreads at its first reading, is written at its
// nodes' starting rungs and reported as not reading back, in the bytes RenderUnsearched writes.
func TestTheUnsearchedRendersReadNothingBeyondABlocksFirstReading(t *testing.T) {
	t.Parallel()
	doc := craftedDocument()
	markdown, _, err := RenderUnsearched(doc)
	if err != nil {
		t.Fatal(err)
	}
	every := func(int) bool { return true }
	for _, row := range []struct {
		name     string
		read     func(int) bool
		readings int
	}{{"reading every block", every, 1}, {"reading none", nil, 0}} {
		budget := &spellBudget{}
		r, readsBack, err := renderUnsearched(doc, maxSpanCells, true, true, row.read, budget)
		if err != nil {
			t.Fatal(err)
		}
		if budget.searches != 0 || budget.readings != row.readings {
			t.Fatalf("%s: %d readings, %d of them searches, want %d first readings and no search", row.name, budget.readings, budget.searches, row.readings)
		}
		if r.b.String() != markdown || readsBack != (row.read == nil) {
			t.Fatalf("%s: wrote RenderUnsearched's bytes %v, reads back %v", row.name, r.b.String() == markdown, readsBack)
		}
	}
	if _, _, _, readsBack, err := mustValid(t, doc).RenderUnsearchedReading(every); err != nil || readsBack {
		t.Fatalf("RenderUnsearchedReading reads the crafted paragraph back (%v)", err)
	}
	var budget SpanBudget
	budget.cells = maxSpanCells
	if spent, err := budget.RenderUnsearched(doc); err != nil || spent != markdown {
		t.Fatalf("SpanBudget.RenderUnsearched writes otherwise than RenderUnsearched (%v)", err)
	}
}

// An unsearched splice writes each block it changes or inserts at its nodes' starting rungs and
// reads it once: what RenderUnsearched writes for the new document, reading back where the
// changed block does, and not where it is the crafted paragraph.
func TestAnUnsearchedSpliceWritesWhatTheUnsearchedRenderWrites(t *testing.T) {
	t.Parallel()
	doc := craftedDocument()
	markdown, offsets, layout, err := mustValid(t, doc).RenderUnsearched()
	if err != nil {
		t.Fatal(err)
	}
	changed := func(index int, block *Node) *Node {
		after := &Node{Type: "doc", Children: append([]*Node(nil), doc.Children...)}
		after.Children[index] = block
		return after
	}
	edited := *doc.Children[0]
	edited.Children = append(append([]*Node(nil), edited.Children...), seededText(" edited"))
	for _, row := range []struct {
		name      string
		index     int
		after     *Node
		readsBack bool
	}{
		{"a title reading back after the crafted paragraph", 1, changed(1, seededParagraph(seededText("see "), seededLink("x", "a\nb"))), true},
		{"the crafted paragraph edited", 0, changed(0, &edited), false},
	} {
		runs := []BlockRun{{Edit: BlockKept, Blocks: row.index}, {Edit: BlockChanged, Blocks: 1}, {Edit: BlockKept, Blocks: 1 - row.index}}
		if row.index == 0 {
			runs = runs[1:]
		} else {
			runs = runs[:2]
		}
		read := func(index int) (*Node, error) { return row.after.Children[index], nil }
		budget := &spellBudget{unread: true}
		spliced, err := layout.splice(markdown, offsets, runs, read, budget)
		if err != nil || spliced == nil {
			t.Fatalf("%s: the change did not splice (%v)", row.name, err)
		}
		want, _, err := RenderUnsearched(row.after)
		if err != nil {
			t.Fatal(err)
		}
		if spliced.markdown != want || spliced.readsBack != row.readsBack || budget.searches != 0 || budget.readings != 1 {
			t.Fatalf("%s: writes RenderUnsearched's bytes %v, reads back %v, %d readings and %d searches, want one first reading",
				row.name, spliced.markdown == want, spliced.readsBack, budget.readings, budget.searches)
		}
		got, _, _, ok, readsBack := layout.SpliceUnsearched(markdown, offsets, runs, read)
		if !ok || got != want || readsBack != row.readsBack {
			t.Fatalf("%s: SpliceUnsearched = ok %v, its bytes %v, reads back %v", row.name, ok, got == want, readsBack)
		}
	}
}

// An unsearched splice that declines reads no block back: neither the block it declines at, a block
// holding a candidate that writes a blank empty code block (G7), nor a block holding a candidate it
// wrote before that one. The whole unsearched render a commit's note takes instead
// (RenderUnsearchedReading) reads each of them, once in all.
func TestAnUnsearchedSpliceThatDeclinesReadsNoBlockTheRenderReadsAgain(t *testing.T) {
	t.Parallel()
	plain := func(text string) *Node { return seededParagraph(seededText(text)) }
	markdown, offsets, layout, err := mustValid(t, roundTripDoc(plain("one"), plain("two"))).RenderUnsearched()
	if err != nil || !layout.incremental {
		t.Fatalf("the document before renders with no incremental layout (%v)", err)
	}
	declining := func() *Node {
		code := &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}}
		callout := &Node{Type: "callout", Attrs: Attrs{Block: BlockValues{"kind": "note", "title": ""}}, Children: []*Node{code}}
		item := &Node{Type: "list_item", Attrs: seededItemAttrs(true), Children: []*Node{seededParagraph(seededText("item "), seededCodeSpan("a``b")), callout}}
		return seededBulletList(item)
	}
	for _, row := range []struct {
		name     string
		after    *Node
		runs     []BlockRun
		inserted []int
	}{
		{"the block it declines at", roundTripDoc(plain("one"), plain("two"), declining()),
			[]BlockRun{{Edit: BlockKept, Blocks: 2}, {Edit: BlockInserted, Blocks: 1}}, []int{2}},
		{"a block before the one it declines at", roundTripDoc(plain("one"), seededParagraph(seededText("see "), seededCodeSpan("a``b")), plain("two"), declining()),
			[]BlockRun{{Edit: BlockKept, Blocks: 1}, {Edit: BlockInserted, Blocks: 1}, {Edit: BlockKept, Blocks: 1}, {Edit: BlockInserted, Blocks: 1}}, []int{1, 3}},
	} {
		t.Run(row.name, func(t *testing.T) {
			EnsureBlockIDs(row.after)
			read := func(index int) (*Node, error) { return row.after.Children[index], nil }
			spliceBudget := &spellBudget{unread: true}
			if spliced, err := layout.splice(markdown, offsets, row.runs, read, spliceBudget); err != nil || spliced != nil {
				t.Fatalf("the insert of a block writing a blank empty code block spliced (%v)", err)
			}
			renderBudget := &spellBudget{}
			if _, _, err := renderUnsearched(row.after, maxSpanCells, true, true, func(index int) bool { return slices.Contains(row.inserted, index) }, renderBudget); err != nil {
				t.Fatal(err)
			}
			if spliceBudget.readings != 0 || renderBudget.readings != len(row.inserted) {
				t.Fatalf("the splice read %d times and the render after it %d, want each of the %d inserted blocks read once, by the render",
					spliceBudget.readings, renderBudget.readings, len(row.inserted))
			}
		})
	}
}

// An unsearched render of a parse of stored markdown writes the stored bytes: each node at the
// rung its markdown wrote it at, read back at its first reading.
func TestTheUnsearchedRenderOfAStoredParseWritesItsStoredBytes(t *testing.T) {
	t.Parallel()
	for _, row := range writerRungRows {
		parsed, err := ParseForWrite(row.stored, nil)
		if err != nil {
			t.Fatal(err)
		}
		markdown, _, _, readsBack, err := mustValid(t, parsed).RenderUnsearchedReading(func(int) bool { return true })
		if err != nil || markdown != row.stored || !readsBack {
			t.Fatalf("%s: RenderUnsearchedReading(ParseForWrite(%q)) = %q, reads back %v, %v", row.name, row.stored, markdown, readsBack, err)
		}
	}
	for _, row := range seededTrees(t)[:200] {
		EnsureBlockIDs(row.tree)
		spelling, _, _ := spelledWith(t, row.tree, 0)
		if !spelling.Rendered {
			continue
		}
		parsed, err := ParseRendering(spelling.Markdown)
		if err != nil {
			t.Fatal(err)
		}
		markdown, _, _, readsBack, err := mustValid(t, parsed).RenderUnsearchedReading(func(int) bool { return true })
		if err != nil || markdown != spelling.Markdown || !readsBack {
			t.Fatalf("%s: RenderUnsearchedReading(ParseRendering(%q)) = %q, reads back %v, %v", row.name, spelling.Markdown, markdown, readsBack, err)
		}
	}
}

func mustValid(t *testing.T, doc *Node) ValidDocument {
	t.Helper()
	valid, err := ValidateDocument(doc, "test")
	if err != nil {
		t.Fatal(err)
	}
	return valid
}
