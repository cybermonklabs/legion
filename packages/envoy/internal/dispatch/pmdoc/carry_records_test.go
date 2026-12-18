package pmdoc

import (
	"errors"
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
		escapes[held.block], flips[held.block] = len(held.unit.Escapes), len(held.unit.Flip)
	}
	if escapes[0] != 1 || flips[1] != 2 || flips[2] != 2 {
		t.Fatalf("the carry units hold escapes %v and item markers %v, want the paragraph's one escape and each list's two markers", escapes, flips)
	}
}
