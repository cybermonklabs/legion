package textparts

import "strings"

const headLines = 2

// Rows answers the rows to read of one stored table, in order, where stored is the table as Changed
// answers it, and next is what stands in its place. Each part holds the rows that differ, and the
// row before and the row after them where there is one; the ranges count from the start of stored and
// of next. A reader reads a part below the first two lines of the table, which are the same in both.
// It reads the whole table where ok is false.
func Rows(stored, next string) (parts []Part, ok bool) {
	f, holes, ok := rowHoles(stored, next)
	if !ok {
		return nil, false
	}
	for _, h := range holes {
		if h.from > headLines {
			h.from--
			h.start -= len(f.piece(h.from))
		}
		if h.to < len(f.blocks) {
			h = f.withRowAfter(h)
		}
		part := f.part(h)
		if last := len(parts) - 1; last >= 0 && parts[last].Stored.End >= part.Stored.Start {
			part.Stored.Start, part.New.Start = parts[last].Stored.Start, parts[last].New.Start
			parts = parts[:last]
		}
		parts = append(parts, part)
	}
	for _, part := range parts {
		if part.Stored.Start == part.Stored.End || !holdsRows(f.text[part.New.Start:part.New.End]) {
			return nil, false
		}
	}
	return parts, true
}

// RowsAlone is Rows without the rows beside those that differ. So a part can hold no row of stored,
// where next has new ones, or no row of next.
func RowsAlone(stored, next string) (parts []Part, ok bool) {
	f, holes, ok := rowHoles(stored, next)
	if !ok {
		return nil, false
	}
	rows := len(f.blocks) - headLines
	for _, h := range holes {
		part := f.part(h)
		if last := len(parts) - 1; last >= 0 && parts[last].Stored.End == part.Stored.Start {
			part.Stored.Start, part.New.Start = parts[last].Stored.Start, parts[last].New.Start
			parts = parts[:last]
		}
		if row := f.text[part.New.Start:part.New.End]; row != "" && !holdsRows(row) || row == "" && h.to-h.from == rows {
			return nil, false
		}
		parts = append(parts, part)
	}
	return parts, true
}

func rowHoles(stored, next string) (f *finder, holes []hole, ok bool) {
	table, text := untilEmptyLine(stored), untilEmptyLine(next)
	if stored[len(table):] != next[len(text):] || !strings.HasSuffix(table, "\n") || !strings.HasSuffix(text, "\n") {
		return nil, nil, false
	}
	f = &finder{stored: table, text: text, blocks: make([]Block, 0, strings.Count(table, "\n")), opening: firstLine}
	for at := 0; at < len(table); {
		end := at + len(firstLine(table[at:]))
		f.blocks = append(f.blocks, Block{Range: Range{at, end}})
		at = end
	}
	if table == text {
		return f, nil, true
	}
	holes = f.differing()
	for index, h := range holes {
		if h.from < headLines {
			return nil, nil, false
		}
		if text[h.end-1] != '\n' {
			holes[index] = f.withRowAfter(h)
		}
	}
	return f, holes, true
}

func (f *finder) withRowAfter(h hole) hole {
	h.end += len(f.piece(h.to))
	h.to++
	return h
}

func holdsRows(text string) bool {
	for rest := text; rest != ""; rest = rest[len(firstLine(rest)):] {
		if rest[0] != '|' {
			return false
		}
	}
	return text != ""
}
