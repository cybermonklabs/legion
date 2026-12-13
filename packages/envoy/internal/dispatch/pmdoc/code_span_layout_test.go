package pmdoc

import (
	"reflect"
	"testing"
)

// A splice renders the blocks it changes or inserts with the code line budget the rest of the
// document spent (Splice, G10), so a block whose code span holds a line ending is spliced as the
// whole render writes it, its work is recorded block by block, a deleted block's work leaves the
// totals, and a splice that the whole render's bound could change refuses.

func codeLayoutParagraph(code string) *Node {
	return &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "x "}, {Type: "text", Text: code, Marks: []Mark{{Type: "inlineCode"}}}}}
}

func plainLayoutParagraph(text string) *Node {
	return &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: text}}}
}

func codeLayoutDocument(blocks ...*Node) *Node {
	return &Node{Type: "doc", Children: blocks}
}

func renderCodeLayout(t *testing.T, doc *Node) (string, []BlockOffset, *Layout) {
	t.Helper()
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	return markdown, offsets, layout
}

// assertCodeLayoutCounts asserts that a layout's code line work is what a fresh whole render of doc
// records, block by block and in all.
func assertCodeLayoutCounts(t *testing.T, name string, layout *Layout, doc *Node) {
	t.Helper()
	_, _, fresh := renderCodeLayout(t, doc)
	if !reflect.DeepEqual(layout.code, fresh.code) || layout.codeReadUnits != fresh.codeReadUnits || layout.codeWritingUnits != fresh.codeWritingUnits {
		t.Fatalf("%s: the layout records code work %v (%d read units, %d writing units), a fresh render %v (%d, %d)",
			name, layout.code, layout.codeReadUnits, layout.codeWritingUnits, fresh.code, fresh.codeReadUnits, fresh.codeWritingUnits)
	}
	r, err := render(doc, maxSpanCells)
	if err != nil {
		t.Fatal(err)
	}
	if layout.codeReadUnits != r.codeWork.readUnits || layout.codeWritingUnits != r.codeWork.writingUnits {
		t.Fatalf("%s: the layout's totals %d and %d are not the render's counters %+v", name, layout.codeReadUnits, layout.codeWritingUnits, r.codeWork)
	}
}

func TestASpliceOfABlockWithACodeLineEndingIsTheWholeRender(t *testing.T) {
	t.Parallel()
	doc := codeLayoutDocument(plainLayoutParagraph("a"), codeLayoutParagraph("b\n# c"), plainLayoutParagraph("d"))
	markdown, offsets, layout := renderCodeLayout(t, doc)
	next := replaceBlocks(doc, map[int]*Node{1: codeLayoutParagraph("e\n- f\nk")})
	runs := changedRuns(len(doc.Children), []int{1})
	if !assertSpliceIsWhole(t, "a code span with line endings", markdown, offsets, layout, next, runs) {
		t.Fatal("Splice of a block whose code span holds a line ending refused")
	}
	got, _, spliced, _ := layout.Splice(markdown, offsets, runs, func(index int) (*Node, error) { return next.Children[index], nil })
	if want, err := Render(next); err != nil || got != want {
		t.Fatalf("Splice wrote %q, Render writes %q (%v)", got, want, err)
	}
	if spliced.code[1].readUnits == 0 || spliced.code[1].writingUnits == 0 {
		t.Fatalf("the spliced block's code work is not recorded: %v", spliced.code)
	}
	assertCodeLayoutCounts(t, "after the splice", spliced, next)

	// A deleted block's work leaves the totals and an inserted block's joins them, wherever it
	// stands: the code paragraph is deleted and another is inserted after the last block.
	moved := codeLayoutDocument(plainLayoutParagraph("a"), plainLayoutParagraph("d"), codeLayoutParagraph("g\n> h"))
	moves := []BlockRun{{BlockKept, 1}, {BlockDeleted, 1}, {BlockKept, 1}, {BlockInserted, 1}}
	if !assertSpliceIsWhole(t, "a code paragraph deleted and another inserted", markdown, offsets, layout, moved, moves) {
		t.Fatal("Splice of a deleted and an inserted code paragraph refused")
	}
	_, _, spliced, _ = layout.Splice(markdown, offsets, moves, func(index int) (*Node, error) { return moved.Children[index], nil })
	assertCodeLayoutCounts(t, "after the deletion and insertion", spliced, moved)
}

func TestTwoSplicesInARowKeepTheCodeWorkOfAFreshRender(t *testing.T) {
	t.Parallel()
	doc := codeLayoutDocument(codeLayoutParagraph("a\n# b"), codeLayoutParagraph("c\n- d"), codeLayoutParagraph("e\n> f"))
	markdown, offsets, layout := renderCodeLayout(t, doc)
	assertCodeLayoutCounts(t, "the first render", layout, doc)
	read := func(doc *Node) func(int) (*Node, error) {
		return func(index int) (*Node, error) { return doc.Children[index], nil }
	}
	first := replaceBlocks(doc, map[int]*Node{1: codeLayoutParagraph("g\n- h\n- i\nj")})
	markdown, offsets, layout, ok := layout.Splice(markdown, offsets, changedRuns(len(doc.Children), []int{1}), read(first))
	if !ok {
		t.Fatal("the first splice refused")
	}
	assertCodeLayoutCounts(t, "after the first splice", layout, first)
	second := replaceBlocks(first, map[int]*Node{0: plainLayoutParagraph("k"), 2: codeLayoutParagraph("l\n=\nm\n1. n")})
	markdown, _, layout, ok = layout.Splice(markdown, offsets, changedRuns(len(doc.Children), []int{0, 2}), read(second))
	if !ok {
		t.Fatal("the second splice refused")
	}
	if want, err := Render(second); err != nil || markdown != want {
		t.Fatalf("the second splice wrote %q, Render writes %q (%v)", markdown, want, err)
	}
	assertCodeLayoutCounts(t, "after the second splice", layout, second)
}

func TestASpliceRefusesWhereTheWholeRenderReachesACodeLineBound(t *testing.T) {
	// Not parallel: changes the read budget and the default logger.
	doc := codeLayoutDocument(plainLayoutParagraph("a"), codeLayoutParagraph("b\n# c"), codeLayoutParagraph("d\n- e"))
	measured, err := render(doc, maxSpanCells)
	if err != nil {
		t.Fatal(err)
	}
	spent := measured.codeWork.readUnits
	read := func(doc *Node) func(int) (*Node, error) {
		return func(index int) (*Node, error) { return doc.Children[index], nil }
	}

	// The whole render reaches the read bound in its last block, so its layout refuses every splice,
	// even of a block holding no code: without the bound, the last block would be decided by reading.
	codeBudgetLimits(t, spent-1, codeLineWritingBudget)
	markdown, offsets, layout := renderCodeLayout(t, doc)
	next := replaceBlocks(doc, map[int]*Node{0: plainLayoutParagraph("z")})
	if _, _, _, ok := layout.Splice(markdown, offsets, changedRuns(len(doc.Children), []int{0}), read(next)); ok {
		t.Fatal("Splice answered for a render that reached the read bound")
	}

	// The whole render spends exactly the budget; a block spliced in that spends more would reach the
	// bound, as the whole render of the new document does, so the splice refuses.
	codeBudgetLimits(t, spent, codeLineWritingBudget)
	markdown, offsets, layout = renderCodeLayout(t, doc)
	if !layout.incremental {
		t.Fatal("a render that spends exactly its budget is not incremental")
	}
	costlier := replaceBlocks(doc, map[int]*Node{1: codeLayoutParagraph("b\n# c\n- f\n> g")})
	if _, _, _, ok := layout.Splice(markdown, offsets, changedRuns(len(doc.Children), []int{1}), read(costlier)); ok {
		t.Fatal("Splice answered with a block that reaches the read bound")
	}
	r, err := render(costlier, maxSpanCells)
	if err != nil {
		t.Fatal(err)
	}
	if !r.codeWork.spent {
		t.Fatalf("control: the whole render of the costlier document reaches no bound: %+v", r.codeWork)
	}
}
