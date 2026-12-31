//go:build testhooks

package pmdoc

import (
	"maps"
	"slices"
	"testing"
)

func TestAMovesShareThatRunsOutInsideItsSettleChargesAndPairsAlikeOnEveryRun(t *testing.T) {
	t.Parallel()
	const (
		liveText   = "> a\n\n> b\n>\n> c\n\n> a\n\n> b\n>\n> c\n"
		uploadText = "> b\n>\n> c\n\n> a\n\n> b\n>\n> c\n\n> a\n"
		runs       = 20
		below      = 200
	)
	_, _, live, _ := liveMarkdown(t, liveText)
	compared := StripAnchorMarks(live)
	next, err := parseUnstamped(uploadText, NewWriteBudget())
	if err != nil {
		t.Fatal(err)
	}
	quotes := func(tree *Node) []int {
		var sizes []int
		for _, block := range tree.Children {
			if block.Type == "blockquote" {
				sizes = append(sizes, len(block.Children))
			}
		}
		return sizes
	}
	if !slices.Equal(quotes(compared), []int{1, 2, 1, 2}) || !slices.Equal(quotes(next), []int{2, 1, 2, 1}) {
		t.Fatalf("the live quotes hold %v paragraphs and the uploaded ones %v, want two containers of one and of two paragraphs, each copied twice on each side", quotes(compared), quotes(next))
	}
	written := writtenBlockIDs(next)
	settles := func(budget int) bool {
		preset := false
		alignProbedForTest(compared, next, written, budget, alignOptions{preset: func(int) { preset = true }})
		return preset
	}
	full := alignForTest(compared, next, written, alignBudget)
	if len(full.parts) != 1 || !settles(full.charged) {
		t.Fatalf("the upload aligns in %d parts and its moves path settles %t at the %d units it charges, want one part whose moves path settles", len(full.parts), settles(full.charged), full.charged)
	}
	low, settled := 0, full.charged
	for settled-low > 1 {
		if middle := (low + settled) / 2; settles(middle) {
			settled = middle
		} else {
			low = middle
		}
	}
	walked := func(budget int) (*alignedUpload, int) {
		walks := &readingWalks{}
		alignment := alignProbedForTest(compared, next, written, budget, alignOptions{walks: walks})
		return alignment, walks.charged
	}
	_, atSettled := walked(settled)
	fewest := atSettled
	for budget := max(0, settled-below); budget <= settled; budget++ {
		first, units := walked(budget)
		fewest = min(fewest, units)
		for run := 1; run < runs; run++ {
			again := alignForTest(compared, next, written, budget)
			if again.charged != first.charged || !maps.Equal(again.pairs, first.pairs) {
				t.Fatalf("at budget %d, %d units short of the %d at which the moves path settles, run %d charges %d and pairs %d blocks, where run 0 charges %d and pairs %d",
					budget, settled-budget, settled, run, again.charged, len(again.pairs), first.charged, len(first.pairs))
			}
		}
	}
	if fewest >= atSettled {
		t.Errorf("each budget from %d to %d charges the moves walks %d units, as the %d at which the moves path settles does, so no budget runs out before the settle loop's walks",
			max(0, settled-below), settled, fewest, settled)
	}
}
