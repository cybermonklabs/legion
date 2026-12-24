package pmdoc

import (
	"errors"
	"maps"
	"strings"
	"testing"
)

// TestACarryAnswersFromTheRendersCensus holds the carry's readers to the carry units the render
// recorded of each top-level block (the census, renderWithLayout): before any read measures the
// layout's records, CarryStream answers the whole render's carry from them, composed with no render
// and no parse, CarryAskNodes the asks' nodes and TypedFactsTree a tree; once MeasureBlocks has
// measured the records, each answers the same from them.
func TestACarryAnswersFromTheRendersCensus(t *testing.T) {
	t.Parallel()
	tree := parsedTree(t, "Intro with a call[^n].\n\n- one\n- two\n\n:::ask{#q1}\nWhich day?\n:::\n\n[^n]: A note.\n")
	markdown, offsets, layout, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	opts := CarryOptions{Mask: CarryAnswer, ApproverAnswered: map[string]bool{"q1": true}}
	neutral, took := NeutralCarry(tree, opts)
	want, err := Render(neutral)
	if err != nil {
		t.Fatal(err)
	}
	for _, measured := range []bool{false, true} {
		if measured {
			measureLayout(t, markdown, layout, tree)
		}
		if _, ok := layout.TypedFactsTree(); !ok {
			t.Fatalf("measured %t: the layout answers no typed-facts tree", measured)
		}
		var stream CarryStream
		var streamErr error
		wholeRenders, blockRenders, parses := RenderActivityForTest(func() { stream, streamErr = layout.CarryStream(markdown, offsets, opts) })
		if streamErr != nil || stream.String() != want || stream.Took != took {
			t.Fatalf("measured %t: the layout's carry is %q (took %v, %v), the whole render's %q (took %v)", measured, stream.String(), stream.Took, streamErr, want, took)
		}
		if wholeRenders != 0 || blockRenders != 0 || parses != 0 {
			t.Fatalf("measured %t: the layout's carry rendered %d documents and %d blocks and parsed %d", measured, wholeRenders, blockRenders, parses)
		}
		if nodes, ok := layout.CarryAskNodes(); !ok || nodes["q1"] == nil {
			t.Fatalf("measured %t: the layout's ask nodes are %v (%v), want q1's", measured, nodes, ok)
		}
	}
}

// A kept ask holding a server attribute as null - which writes no bytes, so no byte check sees it -
// is carried as the new version's tree carries it: the unit its render recorded holds the
// attribute as that tree held it, a splice that keeps the ask keeps the unit, and the stream of
// the spliced layout answers NeutralCarry of the new version's tree on bytes and on Took.
func TestAKeptAskHoldingANullServerAttributeCarriesAsItsTree(t *testing.T) {
	t.Parallel()
	const source = "First paragraph.\n\n:::ask{#q1}\nWhich day?\n:::\n"
	plain, err := Render(parsedTree(t, source))
	if err != nil {
		t.Fatal(err)
	}
	var tree *Node
	var markdown string
	var offsets []BlockOffset
	var layout *Layout
	for _, name := range askServerAttributes(t) {
		candidate := parsedTree(t, source)
		ask := candidate.Children[1]
		ask.Attrs.Block = maps.Clone(ask.Attrs.Block)
		if ask.Attrs.Block == nil {
			ask.Attrs.Block = BlockValues{}
		}
		ask.Attrs.Block[name] = nil
		if written, writtenOffsets, writtenLayout, err := RenderWithLayout(candidate); err == nil && written == plain {
			tree, markdown, offsets, layout = candidate, written, writtenOffsets, writtenLayout
			break
		}
	}
	if tree == nil {
		t.Fatal("no server attribute of an ask renders held as null as it does absent: the test compares nothing")
	}
	next := document(parsedTree(t, "First paragraph, changed.\n").Children[0], tree.Children[1])
	nextMarkdown, nextOffsets, spliced, ok, cause, _ := layout.AgentSplice(markdown, offsets,
		[]BlockRun{{Edit: BlockChanged, Blocks: 1}, {Edit: BlockKept, Blocks: 1}},
		func(index int) (*Node, error) { return next.Children[index], nil })
	if !ok {
		t.Fatalf("the splice declined (%s)", cause)
	}
	for _, mask := range []CarryMask{CarryAttributes, CarryAttributes | CarryReading} {
		opts := CarryOptions{Mask: mask, Version: true}
		neutral, took := NeutralCarry(next, opts)
		want, err := Render(neutral)
		if err != nil {
			t.Fatal(err)
		}
		if !took {
			t.Fatalf("mask %d: NeutralCarry takes nothing of the null attribute: the test compares nothing", mask)
		}
		stream, err := spliced.CarryStream(nextMarkdown, nextOffsets, opts)
		if err != nil || stream.String() != want || stream.Took != took {
			t.Errorf("mask %d: the spliced layout's carry is %q (took %v, %v); NeutralCarry of the new tree is %q (took %v)", mask, stream.String(), stream.Took, err, want, took)
		}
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
		escapes[held.block], flips[held.block] = len(held.unit.extra().escapes), len(held.unit.flip)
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
	if len(units) == 0 || units[0].unit.extra().record == nil {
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
	breakLeaves(units[0].unit.extra().record)
	panicked, streamErr := stream(markdown)
	if panicked != nil {
		t.Fatalf("CarryStream let a panic out of pmdoc: %v", panicked)
	}
	if !errors.Is(streamErr, ErrPanic) {
		t.Fatalf("CarryStream with a record it cannot place answers %v, want ErrPanic", streamErr)
	}
}
