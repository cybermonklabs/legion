package docs

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func TestACommentOnEqualTableCellsStandsOnTheCellsItWasMadeOn(t *testing.T) {
	t.Parallel()
	const (
		text  = "Intro.\n\n| Part | Read | Written |\n| :--- | :--- | :--- |\n| Pumps | yes | yes |\n| Valves | yes | yes |\n| Gauges | yes | yes |\n\nOther.\n\nTail.\n"
		plain = "Intro. | Part | Read | Written | Pumps | yes | yes | Valves | yes | yes | Gauges | yes | yes | Other. | Tail."
	)
	drawn := func(marked []int, changes ...string) string {
		blocks := strings.Split(plain, " | ")
		for _, block := range marked {
			blocks[block] = "[" + blocks[block] + "]"
		}
		return strings.NewReplacer(changes...).Replace(strings.Join(blocks, " | "))
	}
	quote := func(cells int) string { return strings.TrimSpace(strings.Repeat("yes ", cells)) }
	column := []int{5, 8, 11}
	copyColumn := func(_ *testing.T, tree *pmdoc.Node) {
		blocks := onePlaceTextblocks(tree)
		run := copyOfNode(blocks[5].Children[0])
		run.Text = "yes yes yes"
		blocks[13].Children = append(blocks[13].Children, run)
	}
	typeBehind := func(_ *testing.T, tree *pmdoc.Node) {
		cell := onePlaceTextblocks(tree)[8]
		run := copyOfNode(cell.Children[0])
		run.Text, run.Marks = " yes", nil
		cell.Children = append(cell.Children, run)
	}
	emptied := func(d *onePlaceDocument, t *testing.T, cell int, left ...int) string {
		d.peerEdits(t, deleteWords(cell, "yes"))
		blocks := strings.Split(drawn(left), " | ")
		blocks[cell] = ""
		return strings.Join(blocks, " | ")
	}
	for _, test := range []struct {
		name  string
		cells []int
		step  func(d *onePlaceDocument, t *testing.T) onePlaceWant
		mayBe *onePlaceWant
	}{
		{"a column, nothing after it", column, func(*onePlaceDocument, *testing.T) onePlaceWant {
			return onePlaceWant{drawn: drawn(column), quote: quote(3)}
		}, nil},
		{"two cells side by side, nothing after them", []int{8, 9}, func(*onePlaceDocument, *testing.T) onePlaceWant {
			return onePlaceWant{drawn: drawn([]int{8, 9}), quote: quote(2)}
		}, nil},
		{"two rows of two cells, nothing after them", []int{5, 6, 8, 9}, func(*onePlaceDocument, *testing.T) onePlaceWant {
			return onePlaceWant{drawn: drawn([]int{5, 6, 8, 9}), quote: quote(4)}
		}, nil},
		{"the column is copied elsewhere as one run", column, func(d *onePlaceDocument, t *testing.T) onePlaceWant {
			d.peerEdits(t, copyColumn)
			return onePlaceWant{drawn: drawn(column, "Other.", "Other.yes yes yes"), quote: quote(3)}
		}, nil},
		{"a marked cell is copied out of the table", column, func(d *onePlaceDocument, t *testing.T) onePlaceWant {
			d.peerEdits(t, copyWords(8, "yes", 13, "Other."))
			return onePlaceWant{drawn: drawn(column, "Other.", "Other.[yes]"), quote: quote(3), names: "table"}
		}, nil},
		{"a cell of the column is emptied", column, func(d *onePlaceDocument, t *testing.T) onePlaceWant {
			return onePlaceWant{drawn: emptied(d, t, 8, 5, 11), quote: quote(2)}
		}, nil},
		{"one of two cells side by side is emptied", []int{8, 9}, func(d *onePlaceDocument, t *testing.T) onePlaceWant {
			return onePlaceWant{drawn: emptied(d, t, 8, 9), quote: quote(1)}
		}, nil},
		{"one of two cells in a column is emptied", []int{5, 8}, func(d *onePlaceDocument, t *testing.T) onePlaceWant {
			return onePlaceWant{drawn: emptied(d, t, 5, 8), quote: quote(1)}
		}, nil},
		{"the word is typed again behind the first of two cells", []int{8, 9}, func(d *onePlaceDocument, t *testing.T) onePlaceWant {
			d.peerEdits(t, typeBehind)
			return onePlaceWant{drawn: drawn([]int{8, 9}, "Valves | [yes]", "Valves | [yes] yes"), quote: quote(2)}
		}, nil},
		{"an upload changes only another paragraph", column, func(d *onePlaceDocument, t *testing.T) onePlaceWant {
			d.upload(t, "Tail.", "End.")
			return onePlaceWant{drawn: drawn(column, "Tail.", "End."), quote: quote(3)}
		}, nil},
		{"an upload changes a cell of the column", column, func(d *onePlaceDocument, t *testing.T) onePlaceWant {
			d.upload(t, "| Valves | yes |", "| Valves | no |")
			return onePlaceWant{drawn: strings.Replace(drawn([]int{5, 11}), "Valves | yes", "Valves | no", 1), quote: quote(2)}
		}, nil},
		{"an upload changes one of two cells side by side", []int{8, 9}, func(d *onePlaceDocument, t *testing.T) onePlaceWant {
			d.upload(t, "| Valves | yes |", "| Valves | no |")
			return onePlaceWant{drawn: strings.Replace(drawn([]int{9}), "Valves | yes", "Valves | no", 1), quote: quote(1)}
		}, &onePlaceWant{drawn: strings.Replace(plain, "Valves | yes", "Valves | no", 1), quote: quote(2)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			d := newOnePlaceText(t, newOnePlaceService(t), text)
			for _, kind := range []onePlaceKind{onePlaceOpenComment, onePlaceOpenAsk} {
				if anchored := d.anchorOnBlocks(t, kind, test.cells...); anchored.Quote != quote(len(test.cells)) {
					t.Fatalf("%s was created on %q, want the words of its %d cells", kind.name, anchored.Quote, len(test.cells))
				}
			}
			d.settle(t)
			d.requireStanding(t, "after the create", drawn(test.cells))
			want := test.step(d, t)
			d.settle(t)
			if test.mayBe != nil && drawPlaces(liveTree(t, d.service, d.artifactID), d.anchors[0].mark, d.anchors[0].id) == test.mayBe.drawn {
				want = *test.mayBe
			}
			d.require(t, want)
		})
	}
}
