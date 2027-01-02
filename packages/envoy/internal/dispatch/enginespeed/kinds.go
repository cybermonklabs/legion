package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// kind is one kind of place at which a stretch may end: how a block that holds it is made, and where
// its changes stand. Without places, they stand anywhere.
type kind struct {
	name   string
	make   func(w *writer) string
	places func(w *writer, op string, block *pmdoc.Node, text string) []oneChange
}

const (
	atCellsEnd    = "at the end of a cell"
	inMarkedRun   = "in a marked run"
	besideASign   = "in a marked run, with a lone sign outside"
	stretchesEach = 200
)

var loneSigns = []string{"*", "_", "~", "["}

var kinds = []kind{
	{"a cell with an upright line", tableOf(func(w *writer) string {
		return w.around([]string{`\|`, w.word() + `\|` + w.word(), `\| ` + w.word()}[w.random.IntN(3)])
	}), cellEnds(false)},
	{"a cell with an upright line in code", tableOf(func(w *writer) string {
		return w.around([]string{"`" + w.word() + ` \| ` + w.word() + "`", "`" + w.word() + `\|` + "`"}[w.random.IntN(2)])
	}), cellEnds(false)},
	{"the last cell of a row", tableOf(func(w *writer) string { return w.cell() }), cellEnds(true)},
	{"an empty cell beside it", func(w *writer) string {
		return w.table(func() (string, string) {
			if w.random.IntN(2) == 0 {
				return "", w.cell()
			}
			return w.cell(), ""
		})
	}, cellEnds(false)},
	{"a cell that begins or ends in bold", tableOf(func(w *writer) string { return w.withMarkedEnd("**", "**") }), cellEnds(false)},
	{"a cell that begins or ends in a link", tableOf(func(w *writer) string {
		return w.withMarkedEnd("[", "](https://example.com/"+w.word()+")")
	}), cellEnds(false)},
	{"a cell whose last words stand in it several times", tableOf(func(w *writer) string {
		last := w.words(1 + w.random.IntN(6))
		return strings.Join([]string{last, w.words(3), last, w.words(2), last}, " ")
	}), cellEnds(false)},
	{"a cell of a table in a list", nested("- ", "  "), cellEnds(false)},
	{"a cell of a table in a quotation", nested("> ", "> "), cellEnds(false)},
	{"a marked run with a lone sign", func(w *writer) string {
		marks := [][2]string{{"**", "**"}, {"*", "*"}, {"~~", "~~"}, {"[", "](https://example.com/" + w.word() + ")"}}[w.random.IntN(4)]
		words := strings.Fields(w.words(24 + w.random.IntN(16)))
		for range 1 + w.random.IntN(3) {
			at := w.random.IntN(len(words))
			sign := loneSigns[w.random.IntN(len(loneSigns))]
			words[at] = []string{sign + words[at], words[at] + sign, `\` + sign + words[at], words[at] + `\` + sign, sign, `\` + sign}[w.random.IntN(6)]
		}
		return w.words(4) + " " + marks[0] + strings.Join(words, " ") + marks[1] + " " + w.words(4)
	}, nil},
}

func (w *writer) around(middle string) string {
	return w.words(w.random.IntN(6)+1) + " " + middle + " " + w.words(w.random.IntN(6)+1)
}

func (w *writer) cell() string {
	words := strings.Fields(w.words(3 + w.random.IntN(14)))
	for range w.random.IntN(3) {
		at := w.random.IntN(len(words))
		words[at] = []string{"`" + w.word() + "`", "**" + w.words(2) + "**", "*" + w.word() + "*", `\*` + w.word(), w.underscored()}[w.random.IntN(5)]
	}
	return strings.Join(words, " ")
}

func (w *writer) withMarkedEnd(open, closed string) string {
	marked := open + w.words(1+w.random.IntN(8)) + closed
	if w.random.IntN(2) == 0 {
		return marked + " " + w.words(1+w.random.IntN(8))
	}
	return w.words(1+w.random.IntN(8)) + " " + marked
}

func (w *writer) table(row func() (string, string)) string {
	rows := []string{"| " + w.word() + " | " + w.word() + " |", "| --- | --- |"}
	for range 1 + w.random.IntN(4) {
		left, right := row()
		rows = append(rows, "| "+left+" | "+right+" |")
	}
	return strings.Join(rows, "\n")
}

func tableOf(cell func(w *writer) string) func(w *writer) string {
	return func(w *writer) string {
		return w.table(func() (string, string) { return cell(w), cell(w) })
	}
}

func nested(first, rest string) func(w *writer) string {
	return func(w *writer) string {
		return first + strings.ReplaceAll(tableOf((*writer).cell)(w), "\n", "\n"+rest)
	}
}

// cellsOf gives the letters of each cell of a table's text, which stand between its upright lines.
func cellsOf(text string) []span {
	var out []span
	for at := 0; at < len(text); {
		end := len(text)
		if next := strings.IndexByte(text[at:], '\n'); next >= 0 {
			end = at + next
		}
		from := -1
		for place := at; place < end; place++ {
			if text[place] != '|' || text[place-min(place, 1)] == '\\' {
				continue
			}
			if from >= 0 && !strings.Contains(text[from:place], "---") {
				out = append(out, span{min(from+1, place), max(place-1, min(from+1, place))})
			}
			from = place + 1
		}
		at = end + 1
	}
	return out
}

// cellEnds changes the first or the last letters of one cell of a table with two cells in each row.
func cellEnds(last bool) func(w *writer, op string, block *pmdoc.Node, text string) []oneChange {
	return func(w *writer, op string, block *pmdoc.Node, text string) []oneChange {
		cells := cellsOf(text)
		if op == "edit blocks" {
			cells = textblocksOf(block)
		}
		if len(cells) < 4 {
			return nil
		}
		index := 2 + w.random.IntN(len(cells)-2)
		if last {
			index |= 1
		}
		cell := cells[min(index, len(cells)-1)]
		letters := min(w.random.IntN(12), cell.to-cell.from)
		if w.random.IntN(2) == 0 {
			letters = 0
		}
		added := w.newText()
		if w.random.IntN(2) == 0 {
			added = w.words(1 + w.random.IntN(3))
		}
		if last || w.random.IntN(3) > 0 {
			return []oneChange{{cell.to - letters, cell.to, []string{" ", ""}[w.random.IntN(2)] + added}}
		}
		return []oneChange{{cell.from, cell.from + letters, added + []string{" ", ""}[w.random.IntN(2)]}}
	}
}

// compareKinds compares the changes at each kind of place until enough stretches ended there, with
// the borders where the search puts them and where they do not belong.
func compareKinds(engine *mdengine.Engine, count int, seed uint64, show int) {
	for index, one := range kinds {
		where := atCellsEnd
		if one.places == nil {
			where = besideASign
		}
		for _, moved := range []bool{false, true} {
			sum := map[string]int{}
			for round := uint64(0); sum[where] < stretchesEach && round < 20; round++ {
				found := compareBlocks(engine, count, seed+uint64(index)*100+round, show, moved, &one)
				for name, value := range found {
					sum[name] += value
				}
			}
			fmt.Printf("KIND %s, borders moved %t: changes %d, from pieces %d, differ %d", one.name, moved, sum["changes"], sum["pieces"], sum["differ"])
			for _, name := range slices.Sorted(maps.Keys(sum)) {
				if name != "changes" && name != "pieces" && name != "differ" {
					fmt.Printf(", %s %d", name, sum[name])
				}
			}
			fmt.Println()
		}
	}
}
