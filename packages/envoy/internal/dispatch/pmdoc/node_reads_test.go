package pmdoc

import (
	"slices"
	"strings"
	"testing"
)

func TestTheReadsOfABatchForgetWhatLeftItsDocument(t *testing.T) {
	t.Parallel()
	const rows = 300
	doc := parsedDoc(t, "Before.\n\n| a | b |\n| --- | --- |\n"+strings.Repeat("| one | two |\n", rows))
	blocks, reads := doc.Children, &NodeReads{}
	for edit := range 2 * rows {
		table := *blocks[1]
		table.Children = slices.Clone(table.Children)
		row := *table.Children[1+edit%rows]
		table.Children[1+edit%rows] = &row
		blocks = []*Node{blocks[0], &table}
		for _, block := range blocks {
			reads.holdsAny(block, endsALine, holdsLineEnd)
		}

		reads.keepOnly(blocks)

		weight := 0
		for _, kept := range reads.nodes {
			weight += kept.weight
		}
		if weight != reads.weight {
			t.Fatalf("after edit %d the reads weigh %d, and %d are counted", edit, weight, reads.weight)
		}
		if held := len(reads.nodes); held < rows || held > rows+rows/2 {
			t.Fatalf("after edit %d of a table of %d rows, what was read of %d nodes is held", edit, rows, held)
		}
	}
}
