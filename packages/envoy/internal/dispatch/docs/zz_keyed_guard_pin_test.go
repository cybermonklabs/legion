package docs

import (
	"fmt"
	"testing"
)

// Scratch-only: recordedAskMarksQuery and recordedCommentMarksQuery are held byte for byte to the
// text main's recordedMarksQuery (b8d5819464c5), copied below, answered for each of anchorTargets,
// which recordedMarkRefs read in that order.

func oldRecordedMarksQuery(target anchorTarget) string {
	return fmt.Sprintf(`
		select anchor, %s
		from %s
		where %s
	`, commentMarkType(target.table), target.table, target.anchoredOn())
}

func TestPinStatementsRecordedMarks(t *testing.T) {
	t.Parallel()
	if len(anchorTargets) != 2 || anchorTargets[0] != asksAnchorTarget || anchorTargets[1] != commentsAnchorTarget {
		t.Fatalf("anchorTargets is %+v, want asks then comments, the order recordedMarkRefs reads them", anchorTargets)
	}
	for _, read := range []struct {
		target    anchorTarget
		statement string
	}{{asksAnchorTarget, recordedAskMarksQuery}, {commentsAnchorTarget, recordedCommentMarksQuery}} {
		old := oldRecordedMarksQuery(read.target)
		if read.statement != old {
			t.Errorf("%s: the statement is\n%q\nwant main's\n%q", read.target.table, read.statement, old)
		}
		if read.statement == old+" " {
			t.Errorf("%s: control: the comparison passes a text one byte off main's", read.target.table)
		}
	}
}
