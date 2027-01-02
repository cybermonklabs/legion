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
	valid := validOf(t, doc).ForEdits()
	for edit := range 2 * rows {
		table := *valid.doc.Children[1]
		table.Children = slices.Clone(table.Children)
		row := *table.Children[1+edit%rows]
		table.Children[1+edit%rows] = &row
		next := *valid.doc
		next.Children = []*Node{valid.doc.Children[0], &table}

		var err error
		if valid, err = valid.Edited(&next, "test"); err != nil {
			t.Fatal(err)
		}

		reads := valid.NodeReads()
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
