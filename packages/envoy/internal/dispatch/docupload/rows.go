package docupload

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

type table struct {
	head    string
	heading *pmdoc.Node
}

// rowsInside answers the rows of a table that a stretch changes, where the table's first two lines
// stay as they are.
func rowsInside(s *stretch) []*stretch {
	l := s.in
	block, place := l.blocks[s.from], l.places[s.from]
	if block.Type != "table" || l.table != nil {
		return nil
	}
	head, stored, ok := tableLines(l.text[place.Start:place.End])
	nextHead, next, nextOK := tableLines(strings.Trim(s.text, "\n"))
	if !ok || !nextOK || head != nextHead || len(stored) != len(block.Children)-1 || len(stored) == 0 || len(next) == 0 {
		return nil
	}
	within := l.base + place.Start
	if s.outer == nil {
		within = 0
	}
	rows := &level{
		blocks: block.Children[1:], places: make([]textparts.Block, len(stored)), text: strings.Join(stored, "\n") + "\n",
		base: within + len(head), parent: l.parent, gap: "\n", table: &table{head: head, heading: block.Children[0]},
	}
	spaced, spacedNext := spacedRows(stored), spacedRows(next)
	at := 0
	for index, row := range stored {
		rows.places[index] = textparts.Block{Range: textparts.Range{Start: at, End: at + len(row)}, Kind: "table_row"}
		at += len(row) + 1
	}
	parts, why := textparts.Changed(spaced.text, spaced.rows, spacedNext.text)
	if why != "" || len(parts) == 0 {
		return nil
	}
	out := make([]*stretch, len(parts))
	for index, part := range parts {
		from, to := spaced.at(part.Stored.Start), spaced.at(part.Stored.End)
		changed := next[spacedNext.at(part.New.Start):spacedNext.at(part.New.End)]
		out[index] = &stretch{in: rows, from: from, to: to, outer: s}
		if len(changed) > 0 {
			out[index].text = strings.Join(changed, "\n") + "\n"
		}
	}
	return out
}

func tableLines(text string) (head string, rows []string, ok bool) {
	first := strings.IndexByte(text, '\n')
	if first < 0 {
		return "", nil, false
	}
	second := strings.IndexByte(text[first+1:], '\n')
	if second < 0 {
		return "", nil, false
	}
	head = text[:first+1+second+1]
	rows = strings.Split(text[len(head):], "\n")
	for _, row := range rows {
		if strings.TrimSpace(row) == "" {
			return "", nil, false
		}
	}
	return head, rows, true
}

// spaced is the rows of a table with an empty line between them, so that the finder of changed
// blocks finds changed rows.
type spaced struct {
	text string
	rows []textparts.Block
}

func spacedRows(rows []string) spaced {
	var text strings.Builder
	out := spaced{rows: make([]textparts.Block, len(rows))}
	for index, row := range rows {
		if index > 0 {
			text.WriteString("\n\n")
		}
		out.rows[index] = textparts.Block{Range: textparts.Range{Start: text.Len(), End: text.Len() + len(row)}, Kind: "table_row"}
		text.WriteString(row)
	}
	text.WriteByte('\n')
	out.text = text.String()
	return out
}

// at answers the row that starts at or after the byte.
func (s spaced) at(offset int) int {
	row := 0
	for row < len(s.rows) && s.rows[row].Start < offset {
		row++
	}
	return row
}

// rowsOf takes the reading of some rows under the table's first two lines, and answers the rows.
func (t *table) rowsOf(reading doctext.Reading) (rows []*pmdoc.Node, text string, starts []int, ok bool) {
	if reading.Written == nil || len(reading.Blocks) != 1 || reading.Blocks[0].Type != "table" {
		return nil, "", nil, false
	}
	read := reading.Blocks[0]
	head, lines, ok := tableLines(strings.Trim(reading.Written.Markdown, "\n"))
	if !ok || head != t.head || len(lines) != len(read.Children)-1 || !bare(read.Children[0]).Equal(bare(t.heading)) {
		return nil, "", nil, false
	}
	at := 0
	for _, line := range lines {
		starts = append(starts, at)
		at += len(line) + 1
	}
	return read.Children[1:], strings.Join(lines, "\n"), starts, true
}
