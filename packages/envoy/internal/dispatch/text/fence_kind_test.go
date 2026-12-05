package text

import "testing"

// TestACodeRangeSaysWhetherItsBlockIsFenced reads the shared fence cases
// (testdata/cases/fences.json) with CodeRanges: the code block holding each row's line that is in
// code is Fenced exactly where the row says its block is fenced, so a line indented four columns
// that would open a fence elsewhere stands in an indented block, which is not; and a code span is
// never Fenced.
func TestACodeRangeSaysWhetherItsBlockIsFenced(t *testing.T) {
	for _, c := range readFenceCases(t) {
		ranges := CodeRanges(c.Text)
		for _, candidate := range ranges {
			if !candidate.Block && candidate.Fenced {
				t.Errorf("%s: CodeRanges(%q) reads the span %#v as Fenced", c.Name, c.Text, candidate)
			}
		}
		if c.Reads == "prose" {
			continue
		}
		start, end := fenceCaseLine(c)
		block, holds, _ := blockHolding(ranges, start, end)
		if !holds {
			t.Errorf("%s: CodeRanges(%q) holds line %d (%q) in no code block, want it %s", c.Name, c.Text, c.Line, c.Text[start:end], c.Reads)
			continue
		}
		if block.Fenced != c.Fenced {
			t.Errorf("%s: the code block %#v holding line %d (%q) of %q is Fenced %t, want %t", c.Name, block, c.Line, c.Text[start:end], c.Text, block.Fenced, c.Fenced)
		}
	}
}
