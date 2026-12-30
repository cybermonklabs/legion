package pmdoc

import (
	"fmt"
	"testing"
)

func TestTouchedReadbackLeavesAMeasurementLimitToTheWholeCheck(t *testing.T) {
	t.Parallel()
	before := blocksAlone([]*Node{paragraph("first"), paragraph("last")})
	_, _, layout := measuredReadbackLayout(t, before)
	for _, row := range []struct {
		lines   int
		decided bool
	}{{2, true}, {nodeGuard*MaxDocumentElements + 1, false}} {
		t.Run(fmt.Sprintf("%d lines", row.lines), func(t *testing.T) {
			hardBreak := &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}
			edited := paragraph("a")
			for range row.lines - 1 {
				edited.Children = append(edited.Children, hardBreak, &Node{Type: "text", Text: "a"})
			}
			after := replaceBlocks(before, map[int]*Node{1: edited})
			if err := RefuseMisreadWrite(before, after, nil); err != nil {
				t.Fatalf("the whole check refused the fixture: %v", err)
			}
			if got := layout.WriteReadsBackFromBlocks(WholeDocument(before), WholeDocument(after), changedRuns(2, []int{1})); got != row.decided {
				t.Fatalf("the blocks accepted the write: %t, want %t", got, row.decided)
			}
		})
	}
}
