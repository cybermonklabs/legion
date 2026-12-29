package pmdoc

import (
	"strings"
	"testing"
)

func TestTouchedParseVerdictMatchesTheWholeReadBack(t *testing.T) {
	t.Parallel()
	for _, fixture := range corpusMarkdown(t) {
		t.Run(fixture.name, func(t *testing.T) {
			before, err := Parse(fixture.markdown)
			if err != nil {
				t.Fatal(err)
			}
			before.Children = append(before.Children, paragraph("last"))
			_, _, layout := measuredReadbackLayout(t, before)
			for index := range before.Children {
				after := replaceBlocks(before, map[int]*Node{index: paragraph("edited")})
				runs := changedRuns(len(before.Children), []int{index})
				_, wholeErr := ReadBack(after)
				if read, decided := layout.ReadsBackFromBlocks(before, after, runs); decided && read != (wholeErr == nil) {
					t.Fatalf("block %d: reads=%t, whole=%v", index, read, wholeErr)
				}
				if read := layout.ReadsBack(before, after, runs); read != (wholeErr == nil) {
					t.Fatalf("block %d: fallback reads=%t, whole=%v", index, read, wholeErr)
				}
			}
		})
	}
}

func TestTouchedParseDoesNotTurnAMeasurementLimitIntoAReadBackRefusal(t *testing.T) {
	t.Parallel()
	before := blocksAlone([]*Node{paragraph("first"), paragraph("last")})
	_, _, layout := measuredReadbackLayout(t, before)
	after := replaceBlocks(before, map[int]*Node{1: paragraph(strings.Repeat("a\n", nodeGuard*MaxDocumentElements+1))})
	if _, err := ReadBack(after); err != nil {
		t.Fatalf("the unlimited whole read-back refused the fixture: %v", err)
	}
	runs := changedRuns(2, []int{1})
	if read, decided := layout.ReadsBackFromBlocks(before, after, runs); decided && !read {
		t.Fatal("the measurement guard became a whole read-back refusal")
	}
	if !layout.ReadsBack(before, after, runs) {
		t.Fatal("the exact whole fallback refused the fixture")
	}
}
