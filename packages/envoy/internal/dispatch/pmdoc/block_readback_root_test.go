package pmdoc

import "testing"

func TestTouchedReadbackLeavesDocumentAttributesToTheWholeCheck(t *testing.T) {
	t.Parallel()
	before := blocksAlone([]*Node{paragraph("one"), paragraph("two")})
	_, _, from := measuredReadbackLayout(t, before)
	after := replaceBlocks(before, map[int]*Node{1: paragraph("edited")})
	after.Attrs.carried = map[string]any{"custom": "not rendered"}
	runs := changedRuns(2, []int{1})
	if from.WriteReadsBackFromBlocks(WholeDocument(before), WholeDocument(after), runs) {
		t.Fatal("changed document attributes were accepted from block records")
	}
	if err := RefuseMisreadWrite(before, after, nil); err == nil {
		t.Fatal("the fixture needs the whole check's document-attribute refusal")
	}
	compareBlockReadback(t, before, after, runs)
}
