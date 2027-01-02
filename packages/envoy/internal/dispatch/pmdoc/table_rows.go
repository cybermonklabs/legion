package pmdoc

import (
	"iter"
	"slices"
	"strings"
)

// ReadBackBlockPair is ReadBackBlock of before and of after, which are one block before and after
// an edit. Of two tables that differ only in some rows it reads the header and those rows, so what
// it costs follows the edit and not the length of the table. In the Block of such an answer each
// row that the edit left alone is the table's own node, whether it was read or not. Of two typed
// containers it reads the first, the last and the changed children, and answers so only where both
// come back as they were written. Such an answer has no Block.
//
// Both answers are those of the whole tables where a row that it reads comes back otherwise than it
// was written, before the edit or after it, and where a row that it does not read can be written on
// more than one line. Such a row reads back as several, and moves the rows after it.
//
// The answers from the changed rows hold only together: neither says anything of a row that the
// edit left alone, so SettleDerived may be given them only for the tables of TablePairs. Those of
// the whole blocks are what readBack answers for each. Such an answer holds alone, so a caller can
// keep it for the next edit of the same block.
func ReadBackBlockPair(before, after *Node, reads *NodeReads, readBack func(*Node) BlockReadBack) (BlockReadBack, BlockReadBack) {
	if was, now, ok := unchangedRows(before, after, reads); ok && reads.oneLineEach(before, was) {
		readBefore, beforeOK := readBackRows(before, was, now)
		readAfter, afterOK := readBackRows(after, now, was)
		if beforeOK && afterOK {
			return readBefore, readAfter
		}
	}
	if was, now, ok := reads.changedChildren(before, after); ok && readsBackAsWritten(was) && readsBackAsWritten(now) {
		return BlockReadBack{}, BlockReadBack{}
	}
	return readBack(before), readBack(after)
}

func readsBackAsWritten(block *Node) bool {
	back := ReadBackBlock(block)
	return back.Read == nil && back.Shape == nil
}

func unchangedRows(before, after *Node, reads *NodeReads) (was, now []bool, ok bool) {
	if !plainTable(before, reads) || !plainTable(after, reads) || !before.Children[0].EqualWithBlockIDs(after.Children[0]) {
		return nil, nil, false
	}
	was, now = keptInOrder(before.Children, after.Children, (*Node).EqualWithBlockIDs)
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

func plainTable(table *Node, reads *NodeReads) bool {
	if table == nil || table.Type != "table" || len(table.Children) < 2 || table.Children[0].Type != "table_header_row" {
		return false
	}
	columns := len(table.Children[0].Children)
	return columns > 0 && !slices.ContainsFunc(table.Children, func(row *Node) bool {
		return len(row.Children) != columns || reads.spans(row)
	})
}

func (r *NodeReads) spans(row *Node) bool {
	return r.says(row, spansCells, func() bool {
		countTreeWork(len(row.Children))
		return slices.ContainsFunc(row.Children, func(cell *Node) bool {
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

func (r *NodeReads) oneLineEach(table *Node, unread []bool) bool {
	for index, row := range table.Children {
		if unread[index] && r.holdsAny(row, endsALine, holdsLineEnd) {
			return false
		}
	}
	return true
}

func holdsLineEnd(node *Node) bool {
	ends := func(value string) bool { return strings.ContainsAny(value, "\n\r") }
	switch node.Type {
	case "html":
		return ends(attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value())
	case "image":
		return ends(attrsOf[ImageAttrs](node.Attrs.Core).Alt.Value())
	}
	return ends(node.Text)
}

func readBackRows(table *Node, kept, other []bool) (BlockReadBack, bool) {
	rows := rowsToRead(kept, other)
	read := ReadBackBlock(blockOfParts(table, slices.Insert(slices.Clone(rows), 0, 0)))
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

func rowEnds(markdown string, from, to, rows int) []int {
	ends := make([]int, 0, rows+1)
	for at := from; at < to; at++ {
		if line := strings.IndexByte(markdown[at:to], '\n'); line >= 0 {
			at += line
		} else {
			at = to
		}
		ends = append(ends, at)
	}
	if len(ends) != rows+1 {
		return nil
	}
	return ends[1:]
}

func unchangedRowLines(before, after, written *Node, markdown string) map[*Node]string {
	was, now, ok := unchangedRows(before, after, nil)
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
