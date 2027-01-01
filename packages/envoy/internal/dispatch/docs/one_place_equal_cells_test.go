package docs

import (
	"fmt"
	"slices"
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
	}{
		{"a column, nothing after it", column, func(*onePlaceDocument, *testing.T) onePlaceWant {
			return onePlaceWant{drawn: drawn(column), quote: quote(3)}
		}},
		{"two cells side by side, nothing after them", []int{8, 9}, func(*onePlaceDocument, *testing.T) onePlaceWant {
			return onePlaceWant{drawn: drawn([]int{8, 9}), quote: quote(2)}
		}},
		{"two rows of two cells, nothing after them", []int{5, 6, 8, 9}, func(*onePlaceDocument, *testing.T) onePlaceWant {
			return onePlaceWant{drawn: drawn([]int{5, 6, 8, 9}), quote: quote(4)}
		}},
		{"the column is copied elsewhere as one run", column, func(d *onePlaceDocument, t *testing.T) onePlaceWant {
			d.peerEdits(t, copyColumn)
			return onePlaceWant{drawn: drawn(column, "Other.", "Other.yes yes yes"), quote: quote(3)}
		}},
		{"a marked cell is copied out of the table", column, func(d *onePlaceDocument, t *testing.T) onePlaceWant {
			d.peerEdits(t, copyWords(8, "yes", 13, "Other."))
			return onePlaceWant{drawn: drawn(column, "Other.", "Other.[yes]"), quote: quote(3), names: "table"}
		}},
		{"a cell of the column is emptied", column, func(d *onePlaceDocument, t *testing.T) onePlaceWant {
			return onePlaceWant{drawn: emptied(d, t, 8, 5, 11), quote: quote(2)}
		}},
		{"one of two cells side by side is emptied", []int{8, 9}, func(d *onePlaceDocument, t *testing.T) onePlaceWant {
			return onePlaceWant{drawn: emptied(d, t, 8, 9), quote: quote(1)}
		}},
		{"one of two cells in a column is emptied", []int{5, 8}, func(d *onePlaceDocument, t *testing.T) onePlaceWant {
			return onePlaceWant{drawn: emptied(d, t, 5, 8), quote: quote(1)}
		}},
		{"the word is typed again behind the first of two cells", []int{8, 9}, func(d *onePlaceDocument, t *testing.T) onePlaceWant {
			d.peerEdits(t, typeBehind)
			return onePlaceWant{drawn: drawn([]int{8, 9}, "Valves | [yes]", "Valves | [yes] yes"), quote: quote(2)}
		}},
		{"an upload changes only another paragraph", column, func(d *onePlaceDocument, t *testing.T) onePlaceWant {
			d.upload(t, "Tail.", "End.")
			return onePlaceWant{drawn: drawn(column, "Tail.", "End."), quote: quote(3)}
		}},
		{"an upload changes a cell of the column", column, func(d *onePlaceDocument, t *testing.T) onePlaceWant {
			d.upload(t, "| Valves | yes |", "| Valves | no |")
			return onePlaceWant{drawn: strings.Replace(drawn([]int{5, 11}), "Valves | yes", "Valves | no", 1), quote: quote(2)}
		}},
		{"an upload changes one of two cells side by side, and the comment is an orphan", []int{8, 9}, func(d *onePlaceDocument, t *testing.T) onePlaceWant {
			d.upload(t, "| Valves | yes |", "| Valves | no |")
			return onePlaceWant{drawn: strings.Replace(plain, "Valves | yes", "Valves | no", 1), quote: quote(2)}
		}},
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
			d.require(t, want)
		})
	}
}

func TestAnUploadThatRepeatsTheWordsOfOneCellKeepsTheMarkOnTheOthers(t *testing.T) {
	t.Parallel()
	const table = "Intro.\n\n| Part | Read | Written |\n| :--- | :--- | :--- |\n| Pumps | %s |\n\nTail.\n"
	notes, suggestions := []onePlaceKind{onePlaceOpenComment, onePlaceOpenAsk}, []onePlaceKind{onePlaceReplace, onePlaceDelete}
	both, lastTwo := slices.Concat(notes, suggestions), []int{5, 6}
	for _, row := range []struct {
		name, cells, upload string
		blocks              []int
		kinds               []onePlaceKind
		drawn, quote        string
	}{
		{"behind them", "no | yes", "no | yes, but yes to all", lastTwo, both, "Pumps | [no] | [yes], but yes to all", "no yes"},
		{"before them", "no | yes", "no | a yes and yes", lastTwo, both, "Pumps | [no] | a yes and [yes]", "no yes"},
		{"at both ends", "no | yes", "no | yes and yes", lastTwo, notes, "Pumps | [no] | yes and yes", "no"},
		{"at both ends", "no | yes", "no | yes and yes", lastTwo, suggestions, "Pumps | no | yes and yes", "no yes"},
		{"in the middle alone", "no | yes", "no | a yes or yes now", lastTwo, notes, "Pumps | [no] | a yes or yes now", "no"},
		{"in the middle alone", "no | yes", "no | a yes or yes now", lastTwo, suggestions, "Pumps | no | a yes or yes now", "no yes"},
		{"behind them, and the other cell is the same word", "yes | yes", "yes | yes, but yes to all", lastTwo, both, "Pumps | yes | yes, but yes to all", "yes yes"},
		{"behind them, beside the same word and a third commented cell", "yes | yes", "yes | yes, but yes to all", []int{4, 5, 6}, notes, "[Pumps] | yes | yes, but yes to all", "Pumps"},
	} {
		t.Run(row.name+"/"+row.kinds[0].name, func(t *testing.T) {
			t.Parallel()
			d := newOnePlaceText(t, newOnePlaceService(t), fmt.Sprintf(table, row.cells))
			for _, kind := range row.kinds {
				d.anchorOnBlocks(t, kind, row.blocks...)
			}
			d.settle(t)
			d.upload(t, row.cells, row.upload)
			d.settle(t)
			d.require(t, onePlaceWant{drawn: "Intro. | Part | Read | Written | " + row.drawn + " | Tail.", quote: row.quote})
		})
	}
}
