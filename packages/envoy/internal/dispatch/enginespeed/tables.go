package main

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// tableParts is a change of a table, divided at the ends of its stored rows, each of which is one line
// of its text. A row that changes is asked for as a table of the heading and that row, and lines that
// come between two stored rows as a table of the heading and those lines. Whether the new text is rows
// is the engine's to say.
type tableParts struct {
	whole  blockGiven
	given  []blockGiven
	places []tablePlace
}

// tablePlace is rows of the new table: a run of stored ones, or what the engine answers.
type tablePlace struct {
	first, end int
	asked      int
}

const headLines = 2

func withChildren(node *pmdoc.Node, children ...*pmdoc.Node) *pmdoc.Node {
	out := *node
	out.Children = children
	return &out
}

// tableOf divides a change inside a table, unless it touches the heading.
func tableOf(given blockGiven, op string) (*tableParts, bool) {
	table := given.block
	if table.Type != "table" || given.change.uncut || len(table.Children) < 3 {
		return nil, false
	}
	lines := strings.Split(given.text, "\n")
	if len(lines) != len(table.Children)+1 {
		return nil, false
	}
	t := &tableParts{whole: given}
	if op == "edit blocks" {
		return t, t.edit(lines)
	}
	return t, t.upload(lines)
}

// keep takes the stored row as it is.
func (t *tableParts) keep(row int) {
	if last := len(t.places) - 1; last >= 0 && t.places[last].asked < 0 && t.places[last].end == row {
		t.places[last].end++
		return
	}
	t.places = append(t.places, tablePlace{row, row + 1, -1})
}

func (t *tableParts) ask(one blockGiven) {
	one.change.Footnotes = t.whole.change.Footnotes
	t.places = append(t.places, tablePlace{asked: len(t.given)})
	t.given = append(t.given, one)
}

func (t *tableParts) rowGiven(lines []string, row int) blockGiven {
	table := t.whole.block
	return blockGiven{block: withChildren(table, table.Children[0], table.Children[row]), text: strings.Join([]string{lines[0], lines[1], lines[row+1]}, "\n"), known: t.whole.known}
}

func (t *tableParts) edit(lines []string) bool {
	first, last := t.whole.change.ends()
	at := 1
	for row, node := range t.whole.block.Children {
		size := sizeOf(node)
		if first > at && last < at+size {
			if row == 0 {
				return false
			}
			one := t.rowGiven(lines, row)
			one.change = t.whole.change.moved(1 + sizeOf(one.block.Children[0]) - at)
			t.ask(one)
		} else {
			t.keep(row)
		}
		at += size
	}
	return len(t.given) == 1
}

// resembles says whether the new line is the old one with a change in it, rather than another line.
func resembles(old, next string) bool {
	from, to, _ := textChange(old, next)
	return 2*(from+len(old)-to) > len(old)
}

func (t *tableParts) upload(lines []string) bool {
	next := strings.Split(changedText(t.whole.text, t.whole.change.Changes), "\n")
	if len(next) <= headLines || next[0] != lines[0] || next[1] != lines[1] {
		return false
	}
	rows, now := lines[headLines:], next[headLines:]
	before := units(lines[0]) + 1 + units(lines[1]) + 1
	t.keep(0)
	made := make([]int, len(now))
	for index := range made {
		made[index] = -1
	}
	matched := matchLines(rows, now)
	for row, at := range matched {
		if at >= 0 {
			made[at] = row
		}
	}
	free := 0
	var lone []string
	flush := func() {
		if len(lone) > 0 {
			text := strings.Join(slices.Concat(lines[:headLines], lone), "\n")
			line := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "z"}}}
			t.ask(blockGiven{block: line, text: "z", change: changedBlock{Changes: []oneChange{{0, 1, text}}, uncut: true}})
			lone = nil
		}
	}
	for index, line := range now {
		if row := made[index]; row >= 0 {
			flush()
			t.keep(row + 1)
			free = row + 1
			continue
		}
		like := free
		for like < len(rows) && matched[like] < 0 && !resembles(rows[like], line) {
			like++
		}
		if like == len(rows) || matched[like] >= 0 {
			lone = append(lone, line)
			continue
		}
		flush()
		one := t.rowGiven(lines, like+1)
		one.change = changedBlock{Changes: textChanges(rows[like], line)}.moved(before)
		t.ask(one)
		free = like + 1
	}
	flush()
	return len(t.given) > 0
}

// into puts the rows that the engine answers in the places that they were asked for.
func (t *tableParts) into(written []writtenBlock) (writtenBlock, bool) {
	table := t.whole.block
	lines := strings.Split(t.whole.text, "\n")
	head := lines[0] + "\n" + lines[1] + "\n"
	out := writtenBlock{cut: true}
	rows, texts := make([]*pmdoc.Node, 0, len(table.Children)+1), make([]string, 0, len(lines)+1)
	for _, place := range t.places {
		if place.asked < 0 {
			rows = append(rows, table.Children[place.first:place.end]...)
			from := place.first + 1
			if place.first == 0 {
				from = 0
			}
			texts = append(texts, lines[from:place.end+1]...)
			continue
		}
		got := written[place.asked]
		if got.block == nil || got.block.Type != "table" || len(got.block.Children) < 2 || !got.block.Children[0].Equal(table.Children[0]) {
			return writtenBlock{}, false
		}
		own, ok := strings.CutPrefix(got.text, head)
		if !ok {
			return writtenBlock{}, false
		}
		out.pieces += got.pieces
		rows, texts = append(rows, got.block.Children[1:]...), append(texts, own)
	}
	out.block, out.text = withChildren(table, rows...), strings.Join(texts, "\n")
	return out, len(rows) > 1
}
