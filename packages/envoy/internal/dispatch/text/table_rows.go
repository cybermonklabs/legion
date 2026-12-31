package text

import "strings"

// TableRuleCells is how many cells line writes as a table's delimiter row, `|---|:-:|`, and false for
// a line that is none. The line's indentation is the caller's to judge.
func TableRuleCells[T string | []byte](line T) (cells int, ok bool) {
	hyphensAlone := true
	start := 0
	for at := 0; at <= len(line); at++ {
		if at < len(line) && line[at] != '|' {
			if line[at] != '-' {
				hyphensAlone = false
				if line[at] != ':' && !isMarkdownSpace(line[at]) {
					return 0, false
				}
			}
			continue
		}
		written, blank := tableRuleCell(line, start, at)
		switch {
		case written:
			cells++
		case !blank || start > 0 && at < len(line):
			return 0, false
		}
		if at < len(line) {
			hyphensAlone = false
		}
		start = at + 1
	}
	return cells, cells > 0 && !hyphensAlone
}

func tableRuleCell[T string | []byte](line T, at, end int) (written, blank bool) {
	at, end = trimMarkdownSpace(line, at, end)
	if at == end {
		return false, true
	}
	if line[at] == ':' {
		at++
	}
	if end > at && line[end-1] == ':' {
		end--
	}
	for index := at; index < end; index++ {
		if line[index] != '-' {
			return false, false
		}
	}
	return at < end, false
}

// TableHeaderCells is how many cells line writes as a table's header row, where a `|` that a
// backslash escapes ends none.
func TableHeaderCells[T string | []byte](line T) int {
	at, end := trimMarkdownSpace(line, 0, len(line))
	cells, backslashes := 0, 0
	open := at < end && line[at] != '|'
	for ; at < end; at++ {
		char := line[at]
		if open && char != ' ' && char != '\t' {
			cells++
			open = false
		}
		if char == '|' && backslashes%2 == 0 {
			open = true
		}
		if char == '\\' {
			backslashes++
		} else {
			backslashes = 0
		}
	}
	return cells
}

// ParagraphTable is the table that a paragraph's lines write, read one line at a time. Found is whether
// the lines read so far hold one.
type ParagraphTable struct {
	Found                       bool
	header                      string
	headerBelowText, tableBelow bool
}

// Read takes the paragraph's next line without its indentation, "" where that is four columns or more.
// The paragraph's first line starts it over. Only a line inside all of its containers' markers can be a
// delimiter row.
func (t *ParagraphTable) Read(line string, first, inContainers bool) {
	if first {
		*t = ParagraphTable{}
	} else if inContainers && !t.Found {
		cells, ok := TableRuleCells(line)
		t.Found = ok && cells == TableHeaderCells(t.header)
		t.tableBelow = t.headerBelowText
	}
	t.header, t.headerBelowText = line, !first
}

// Underlined is what line, an underline of `-` or `=`, does under the paragraph. Without a table it makes
// the paragraph a heading. Under a table it is the next row, but for one `-` alone, which ends the table:
// it makes the text above the table's header a heading, and with no such text it is a list item.
func (t *ParagraphTable) Underlined(line string) (heading, ends bool) {
	if !t.Found {
		return true, true
	}
	ends = strings.TrimRight(line, " \t\r") == "-"
	return ends && t.tableBelow, ends
}

func trimMarkdownSpace[T string | []byte](line T, at, end int) (int, int) {
	for at < end && isMarkdownSpace(line[at]) {
		at++
	}
	for at < end && isMarkdownSpace(line[end-1]) {
		end--
	}
	return at, end
}

func isMarkdownSpace(char byte) bool {
	return char == ' ' || char == '\t' || char == '\n' || char == '\r'
}
