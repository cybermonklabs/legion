package pmdoc

import (
	"errors"
	"strings"
	"testing"
)

// TestACarryWaitsForTheLayoutsMeasuredRecords holds the carry's readers to the layout's measured
// records (MeasureBlocks), which hold the carry units: until they are measured, CarryStream answers
// the whole rendering's path (causeBlocksNotMeasured), and CarryAskNodes and TypedFactsTree answer
// false; once they are, each answers from the records, and the stream is the whole render's carry,
// composed with no render and no parse.
func TestACarryWaitsForTheLayoutsMeasuredRecords(t *testing.T) {
	t.Parallel()
	tree := parsedTree(t, "Intro with a call[^n].\n\n- one\n- two\n\n:::ask{#q1}\nWhich day?\n:::\n\n[^n]: A note.\n")
	markdown, offsets, layout, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	opts := CarryOptions{Mask: CarryAnswer, ApproverAnswered: map[string]bool{"q1": true}}
	_, streamErr := layout.CarryStream(markdown, offsets, opts)
	var whole *CarryWholeError
	if !errors.As(streamErr, &whole) || whole.Cause != causeBlocksNotMeasured {
		t.Fatalf("an unmeasured layout's carry answers %v, want CarryWholeError(%q)", streamErr, causeBlocksNotMeasured)
	}
	if nodes, ok := layout.CarryAskNodes(); ok || nodes != nil {
		t.Fatalf("an unmeasured layout's ask nodes are %v (%v), want none and false", nodes, ok)
	}
	if _, ok := layout.TypedFactsTree(); ok {
		t.Fatal("an unmeasured layout answers a typed-facts tree")
	}

	measureLayout(t, markdown, layout, tree)
	neutral, took := NeutralCarry(tree, opts)
	want, err := Render(neutral)
	if err != nil {
		t.Fatal(err)
	}
	var stream CarryStream
	wholeRenders, blockRenders, parses := RenderActivityForTest(func() { stream, streamErr = layout.CarryStream(markdown, offsets, opts) })
	if streamErr != nil || stream.String() != want || stream.Took != took {
		t.Fatalf("a measured layout's carry is %q (took %v, %v), the whole render's %q (took %v)", stream.String(), stream.Took, streamErr, want, took)
	}
	if wholeRenders != 0 || blockRenders != 0 || parses != 0 {
		t.Fatalf("a measured layout's carry rendered %d documents and %d blocks and parsed %d", wholeRenders, blockRenders, parses)
	}
	if nodes, ok := layout.CarryAskNodes(); !ok || nodes["q1"] == nil {
		t.Fatalf("a measured layout's ask nodes are %v (%v), want q1's", nodes, ok)
	}
	if _, ok := layout.TypedFactsTree(); !ok {
		t.Fatal("a measured layout answers no typed-facts tree")
	}
}

// TestMeasureBlocksWritesEachBlockOnce holds MeasureBlocks to one writing of each block: the
// writing that checks a block's bytes (readsItsBytes) is the one its carry unit is read off - the
// escapes a paragraph writes against the document's footnote labels and the markers of a
// top-level list's items - so measuring a document of such blocks writes the blocks a whole render
// writes, and none twice.
func TestMeasureBlocksWritesEachBlockOnce(t *testing.T) {
	t.Parallel()
	lists := parsedTree(t, "- one\n- two\n\n1. first\n2. second\n")
	children := append([]*Node{paragraphOf(textOf("Literal [^n] text."))}, lists.Children...)
	tree := document(append(children, parsedTree(t, "[^n]: A note.\n").Children[0])...)
	var err error
	_, wholeBlocks, _ := RenderActivityForTest(func() { _, err = Render(tree) })
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, layout, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	_, measuredBlocks, _ := RenderActivityForTest(func() { err = layout.MeasureBlocks(markdown, blocksOf(tree)) })
	if err != nil {
		t.Fatalf("measure the layout's blocks: %v", err)
	}
	if measuredBlocks != wholeBlocks {
		t.Fatalf("measuring wrote %d blocks, where a whole render writes %d", measuredBlocks, wholeBlocks)
	}
	units, ok := layout.carryUnits()
	if !ok {
		t.Fatal("a measured layout answers no carry units")
	}
	escapes, flips := map[int32]int{}, map[int32]int{}
	for _, held := range units {
		escapes[held.block], flips[held.block] = len(held.unit.escapes), len(held.unit.flip)
	}
	if escapes[0] != 1 || flips[1] != 2 || flips[2] != 2 {
		t.Fatalf("the carry units hold escapes %v and item markers %v, want the paragraph's one escape and each list's two markers", escapes, flips)
	}
}

// TestACarryTakesTheWholePathOfARenderItCannotComposeFrom holds CarryStream to the whole
// rendering's path where the render itself leaves no carry exact block by block
// (Layout.carryWholeCause), on a measured layout holding an ask: a table whose spans ran past the
// budget answers causeSpansPastTheBudget, and a render that wrote a blank empty code block answers
// causeBlankEmptyCode, for options that take nothing too.
func TestACarryTakesTheWholePathOfARenderItCannotComposeFrom(t *testing.T) {
	t.Parallel()
	ask := func() *Node { return parsedTree(t, ":::ask{#q1 urgency=\"low\"}\nWhich?\n:::\n").Children[0] }
	// The second item is spread and its callout's empty code block is written with a line between
	// its fences, which the browser editor reads as spacing the item.
	emptyCode := &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}}
	callout := &Node{Type: "callout", Attrs: Attrs{BlockID: Some("c-code"), Block: BlockValues{"kind": "note", "title": ""}}, Children: []*Node{emptyCode}}
	item := func(spread bool, children ...*Node) *Node {
		return &Node{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Checked: Null[bool](), Label: Some("•"), ListType: Some("bullet"), Spread: Some(spread)}}, Children: children}
	}
	list := &Node{Type: "bullet_list", Attrs: Attrs{Core: BulletListAttrs{Spread: Some(false)}}, Children: []*Node{
		item(false, paragraphOf(textOf("First."))), item(true, paragraphOf(textOf("Second.")), callout),
	}}
	for _, row := range []struct {
		name  string
		tree  *Node
		opts  CarryOptions
		cause string
	}{
		// colspan 1000 and rowspan 120 charge 999 + 119 x 1000 cells, past maxSpanCells.
		{"spans past the budget beside an ask", document(spannedTable(1000, 120, 120, "spans"), ask()),
			CarryOptions{Mask: CarryAnswer, ApproverAnswered: map[string]bool{"q1": true}}, causeSpansPastTheBudget},
		{"a blank empty code block, for options that take nothing", document(ask(), list), CarryOptions{}, causeBlankEmptyCode},
	} {
		markdown, offsets, layout, err := RenderWithLayout(row.tree)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		measureLayout(t, markdown, layout, row.tree)
		_, streamErr := layout.CarryStream(markdown, offsets, row.opts)
		var whole *CarryWholeError
		if !errors.As(streamErr, &whole) || whole.Cause != row.cause {
			t.Errorf("%s: the carry answers %v, want CarryWholeError(%q)", row.name, streamErr, row.cause)
		}
	}
}

// TestCarryStreamAnswersAPanicAsErrPanic holds CarryStream to the rule of pmdoc's entry points
// (recoverPanic): a record its composer cannot place answers ErrPanic, and lets no panic out of
// pmdoc. An empty text on a layout of two blocks answers that the layout does not describe it.
func TestCarryStreamAnswersAPanicAsErrPanic(t *testing.T) {
	t.Parallel()
	tree := parsedTree(t, "> Intro.\n>\n> :::ask{#q1 urgency=\"low\"}\n> Which?\n> :::\n\nTail.\n")
	markdown, offsets, layout, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	measureLayout(t, markdown, layout, tree)
	opts := CarryOptions{Mask: CarryAnswer, ApproverAnswered: map[string]bool{"q1": true}}
	stream := func(text string) (panicked any, streamErr error) {
		defer func() { panicked = recover() }()
		_, streamErr = layout.CarryStream(text, offsets, opts)
		return nil, streamErr
	}
	if panicked, streamErr := stream(""); panicked != nil || streamErr == nil || !strings.Contains(streamErr.Error(), "does not describe") {
		t.Fatalf("an empty text on a layout of two blocks answers %v (panic %v), want that the layout does not describe it", streamErr, panicked)
	}
	units, _ := layout.carryUnits()
	if len(units) == 0 || units[0].unit.record == nil {
		t.Fatalf("the fixture's quote holds no carry record: %d units", len(units))
	}
	if panicked, streamErr := stream(markdown); streamErr != nil || panicked != nil {
		t.Fatalf("the intact record's carry answers %v (panic %v)", streamErr, panicked)
	}
	var breakLeaves func(*carryRecord)
	breakLeaves = func(r *carryRecord) {
		for i := range r.leaves {
			r.leaves[i].head = carryHead{line: "no such head"}
		}
		for _, child := range r.children {
			breakLeaves(child)
		}
	}
	breakLeaves(units[0].unit.record)
	panicked, streamErr := stream(markdown)
	if panicked != nil {
		t.Fatalf("CarryStream let a panic out of pmdoc: %v", panicked)
	}
	if !errors.Is(streamErr, ErrPanic) {
		t.Fatalf("CarryStream with a record it cannot place answers %v, want ErrPanic", streamErr)
	}
}
