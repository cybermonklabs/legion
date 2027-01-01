package pmdoc

import (
	"iter"
	"slices"
	"strings"
)

// ReadBackBlockPair is ReadBackBlock of before and of after, which are one block before and after
// an edit. Of two tables that differ only in some rows it reads the header and those rows, so what
// it costs follows the edit and not the length of the table. In the Block of such an answer each
// row that the edit left alone is the table's own node, whether it was read or not.
//
// Both answers are those of the whole tables where a row that it reads comes back otherwise than it
// was written, before the edit or after it, and where a row that it does not read can be written on
// more than one line. Such a row reads back as several, and moves the rows after it.
//
// The answers from the changed rows hold only together: neither says anything of a row that the
// edit left alone, so SettleDerived may be given them only for the tables of TablePairs. Those of
// the whole blocks are what readBack answers for each. Such an answer holds alone, so a caller can
// keep it for the next edit of the same block.
func ReadBackBlockPair(before, after *Node, readBack func(*Node) BlockReadBack) (BlockReadBack, BlockReadBack) {
	if was, now, ok := unchangedRows(before, after); ok && keepsOneLineEach(before, was) {
		readBefore, beforeOK := readBackRows(before, was, now)
		readAfter, afterOK := readBackRows(after, now, was)
		if beforeOK && afterOK {
			return readBefore, readAfter
		}
	}
	return readBack(before), readBack(after)
}

func unchangedRows(before, after *Node) (was, now []bool, ok bool) {
	if !plainTable(before) || !plainTable(after) || !before.Children[0].EqualWithBlockIDs(after.Children[0]) {
		return nil, nil, false
	}
	old, next := before.Children, after.Children
	was, now = make([]bool, len(old)), make([]bool, len(next))
	if len(old) == len(next) {
		for index := range old {
			same := old[index].EqualWithBlockIDs(next[index])
			was[index], now[index] = same, same
		}
		return was, now, true
	}
	shorter := min(len(old), len(next))
	start := 0
	for start < shorter && old[start].EqualWithBlockIDs(next[start]) {
		was[start], now[start] = true, true
		start++
	}
	for end := 1; end <= shorter-start && old[len(old)-end].EqualWithBlockIDs(next[len(next)-end]); end++ {
		was[len(old)-end], now[len(next)-end] = true, true
	}
	return was, now, true
}

func rowPairs(was, now []bool) iter.Seq2[int, int] {
	return func(yield func(old, next int) bool) {
		old := 0
		for next, kept := range now {
			if !kept {
				continue
			}
			for !was[old] {
				old++
			}
			if !yield(old, next) {
				return
			}
			old++
		}
	}
}

func plainTable(table *Node) bool {
	if table == nil || table.Type != "table" || len(table.Children) < 2 || table.Children[0].Type != "table_header_row" {
		return false
	}
	columns := len(table.Children[0].Children)
	return columns > 0 && !slices.ContainsFunc(table.Children, func(row *Node) bool {
		return len(row.Children) != columns || slices.ContainsFunc(row.Children, func(cell *Node) bool {
			spans := attrsOf[TableCellAttrs](cell.Attrs.Core)
			return IntOr(spans.Colspan, 1) != 1 || IntOr(spans.Rowspan, 1) != 1
		})
	})
}

func rowsToRead(kept, other []bool) []int {
	var rows []int
	for index, unchanged := range kept {
		if !unchanged {
			rows = append(rows, index)
		}
	}
	if rows == nil {
		rows = []int{max(1, min(slices.Index(other, false), len(kept)-1))}
	}
	return rows
}

func keepsOneLineEach(table *Node, kept []bool) bool {
	for index, row := range table.Children {
		if kept[index] && holdsLineEnd(row) {
			return false
		}
	}
	return true
}

func holdsLineEnd(row *Node) bool {
	found := false
	see := func(value string) {
		found = found || strings.IndexByte(value, '\n') >= 0 || strings.IndexByte(value, '\r') >= 0
	}
	Walk(row, func(node *Node) bool {
		see(node.Text)
		switch node.Type {
		case "html":
			see(attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value())
		case "image":
			see(attrsOf[ImageAttrs](node.Attrs.Core).Alt.Value())
		}
		return !found
	})
	return found
}

func readBackRows(table *Node, kept, other []bool) (BlockReadBack, bool) {
	rows := rowsToRead(kept, other)
	read := ReadBackBlock(tableOfRows(table, rows))
	if read.Read != nil || read.Shape != nil || read.Block == nil {
		return BlockReadBack{}, false
	}
	whole := *read.Block
	whole.Children = slices.Clone(table.Children)
	for index, row := range rows {
		if !kept[row] {
			whole.Children[row] = read.Block.Children[1+index]
		}
	}
	read.Block = &whole
	return read, true
}

func tableOfRows(table *Node, rows []int) *Node {
	small := *table
	small.Children = []*Node{table.Children[0]}
	for _, row := range rows {
		small.Children = append(small.Children, table.Children[row])
	}
	return &small
}

func changedRowsOf(before, after documentText) (was, now documentText, ok bool) {
	kept, stays, ok := unchangedRows(before.doc, after.doc)
	if !ok {
		return documentText{}, documentText{}, false
	}
	old, next := rowLines(before), rowLines(after)
	if old == nil || next == nil || old[0] != next[0] {
		return documentText{}, documentText{}, false
	}
	for was, now := range rowPairs(kept, stays) {
		if old[was] != next[now] {
			return documentText{}, documentText{}, false
		}
	}
	oldRows, nextRows := rowsToCompare(kept, stays)
	return textOfRows(before.doc, old, oldRows), textOfRows(after.doc, next, nextRows), true
}

// rowsToCompare is rowsToRead for the rows of both tables, so that what is read of the one and not
// of the other is what the edit changed.
func rowsToCompare(kept, stays []bool) (old, next []int) {
	old, next = rowsToRead(kept, stays), rowsToRead(stays, kept)
	with := func(rows []int, row int) []int {
		if at, found := slices.BinarySearch(rows, row); !found {
			return slices.Insert(rows, at, row)
		}
		return rows
	}
	for was, now := range rowPairs(kept, stays) {
		switch {
		case was == old[0]:
			return old, with(next, now)
		case now == next[0]:
			return with(old, was), next
		}
	}
	return old, next
}

func rowLines(table documentText) []string {
	head := strings.IndexByte(table.markdown, '\n') + 1
	delimiter := strings.IndexByte(table.markdown[head:], '\n')
	if delimiter < 0 {
		return nil
	}
	lines := strings.Split(table.markdown[head+delimiter+1:], "\n")
	if len(lines) != len(table.doc.Children)-1 {
		return nil
	}
	return slices.Insert(lines, 0, table.markdown[:head+delimiter])
}

func textOfRows(table *Node, lines []string, rows []int) documentText {
	text := lines[0]
	for _, row := range rows {
		text += "\n" + lines[row]
	}
	return documentText{doc: tableOfRows(table, rows), markdown: text}
}

func unchangedRowLines(before, after, written *Node, markdown string) map[*Node]string {
	was, now, ok := unchangedRows(before, after)
	if !ok {
		return nil
	}
	lines := strings.Split(markdown, "\n")
	if len(lines) != len(before.Children)+1 {
		return nil
	}
	lines = slices.Delete(lines, 1, 2)
	unchanged := map[*Node]string{}
	for old, next := range rowPairs(was, now) {
		unchanged[written.Children[next]] = lines[old]
	}
	return unchanged
}
