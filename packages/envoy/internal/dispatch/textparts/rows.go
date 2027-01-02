package textparts

import "strings"

const headLines = 2

// Rows answers the rows to read of one stored table, in order, where stored is the table as Changed
// answers it, and next is what stands in its place. Each part holds the rows that differ, and the
// row before and the row after them where there is one; the ranges count from the start of stored and
// of next. A reader reads a part below the first two lines of the table, which are the same in both.
// It reads the whole table where ok is false.
func Rows(stored, next string) (parts []Part, ok bool) {
	if stored == next {
		return nil, true
	}
	table, text := untilEmptyLine(stored), untilEmptyLine(next)
	if stored[len(table):] != next[len(text):] || !strings.HasSuffix(table, "\n") || !strings.HasSuffix(text, "\n") {
		return nil, false
	}
	f := finder{stored: table, text: text, blocks: make([]Block, 0, strings.Count(table, "\n")), opening: firstLine}
	for at := 0; at < len(table); {
		end := at + len(firstLine(table[at:]))
		f.blocks = append(f.blocks, Block{Range: Range{at, end}})
		at = end
	}
	if len(f.blocks) < headLines || !delimitsHead(f.piece(headLines-1)) {
		return nil, false
	}
	for _, h := range f.differing() {
		if h.from < headLines {
			return nil, false
		}
		if text[h.end-1] != '\n' {
			h = f.withRowAfter(h)
		}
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
		if part.Stored.Start == part.Stored.End || !holdsRows(text[part.New.Start:part.New.End]) {
			return nil, false
		}
	}
	return parts, true
}

func (f *finder) withRowAfter(h hole) hole {
	h.end += len(f.piece(h.to))
	h.to++
	return h
}

func delimitsHead(line string) bool {
	return strings.Contains(line, "-") && strings.Trim(line, "|-: \t\n") == ""
}

func holdsRows(text string) bool {
	for rest := text; rest != ""; rest = rest[len(firstLine(rest)):] {
		if rest[0] != '|' {
			return false
		}
	}
	return text != ""
}
