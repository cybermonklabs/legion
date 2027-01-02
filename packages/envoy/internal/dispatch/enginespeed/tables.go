package main

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// fewRows is a change of some rows of a table, given as a table of the first row and those rows.
type fewRows struct {
	whole      blockGiven
	first, end int
	from, to   int
	head       int
}

func sizeOfRows(rows []*pmdoc.Node) int {
	size := 0
	for _, row := range rows {
		size += sizeOf(row)
	}
	return size
}

// fewRowsOf narrows a change inside a table to the rows that it touches. A row is one line of the
// text, after the first row's line and the line of the alignments.
func fewRowsOf(given blockGiven, op string) (blockGiven, fewRows, bool) {
	table := given.block
	if table.Type != "table" || given.change.Uncut || len(table.Children) < 3 {
		return given, fewRows{}, false
	}
	starts := lineStarts(given.text)
	if len(starts) != len(table.Children)+1 {
		return given, fewRows{}, false
	}
	rows := fewRows{whole: given, head: starts[2]}
	change := given.change
	if op == "edit blocks" {
		at := 1
		for index, row := range table.Children {
			size := sizeOf(row)
			if change.From > at && change.To < at+size {
				rows.first = index
				break
			}
			at += size
		}
		if rows.first == 0 {
			return given, fewRows{}, false
		}
		rows.end = rows.first + 1
		before := sizeOfRows(table.Children[1:rows.first])
		change.From, change.To = change.From-before, change.To-before
	} else {
		from, to := change.From, change.To
		if !isASCII(given.text) {
			from, to = bytesAt(given.text, from, to)
		}
		line := func(at int) int {
			index, found := slices.BinarySearch(starts, at)
			if !found {
				index--
			}
			return index
		}
		first, last := line(from), line(to)
		if first < 2 {
			return given, fewRows{}, false
		}
		rows.first, rows.end = first-1, last
		before := units(given.text[starts[2]:starts[first]])
		change.From, change.To = change.From-before, change.To-before
		change.PieceOnly = false
	}
	rows.from, rows.to = starts[rows.first+1], len(given.text)
	if rows.end+1 < len(starts) {
		rows.to = starts[rows.end+1] - 1
	}
	small := *table
	small.Children = slices.Concat(table.Children[:1], table.Children[rows.first:rows.end])
	return blockGiven{&small, given.text[:rows.head] + given.text[rows.from:rows.to], change}, rows, true
}

// into puts the rows of the small table in the place of those that it was made of.
func (r fewRows) into(written writtenBlock) (writtenBlock, bool) {
	table := r.whole.block
	if written.block.Type != "table" || len(written.block.Children) < 2 || !written.block.Children[0].Equal(table.Children[0]) {
		return writtenBlock{}, false
	}
	head := r.whole.text[:r.head]
	own, ok := strings.CutPrefix(written.text, head)
	if !ok {
		return writtenBlock{}, false
	}
	block := *table
	block.Children = slices.Concat(table.Children[:r.first], written.block.Children[1:], table.Children[r.end:])
	return writtenBlock{block: &block, text: r.whole.text[:r.from] + own + r.whole.text[r.to:], cut: true}, true
}
