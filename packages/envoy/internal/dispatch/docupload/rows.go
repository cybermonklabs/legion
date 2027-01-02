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

func rowsInside(s *stretch) []*stretch {
	l := s.in
	block, place := l.blocks[s.from], l.places[s.from]
	if block.Type != "table" || l.table != nil {
		return nil
	}
	stored, next := l.text[place.Start:place.End], strings.Trim(s.text, "\n")
	head, lines, ok := tableLines(stored)
	if !ok || !strings.HasPrefix(next, head) || len(lines) != len(block.Children)-1 {
		return nil
	}
	parts, ok := textparts.RowsAlone(stored+"\n", next+"\n")
	if !ok || len(parts) == 0 {
		return nil
	}
	within := l.base + place.Start
	if s.outer == nil {
		within = 0
	}
	rows := &level{
		blocks: block.Children[1:], places: make([]textparts.Block, len(lines)), text: stored[len(head):] + "\n",
		first: l.first + place.Start + len(head), base: within + len(head), parent: l.parent, gap: "\n", table: &table{head: head, heading: block.Children[0]},
	}
	at := 0
	for index, line := range lines {
		rows.places[index] = textparts.Block{Range: textparts.Range{Start: at, End: at + len(line)}, Kind: "table_row"}
		at += len(line) + 1
	}
	for index := range parts {
		parts[index].Stored.Start -= len(head)
		parts[index].Stored.End -= len(head)
	}
	return rows.stretches(parts, next+"\n", s.inside(), s)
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

func (t *table) rowsOf(reading doctext.Reading) (rows []*pmdoc.Node, text string, starts []int, ok bool) {
	if reading.Written == nil || len(reading.Blocks) != 1 || reading.Blocks[0].Type != "table" {
		return nil, "", nil, false
	}
	read := reading.Blocks[0]
	head, lines, ok := tableLines(strings.Trim(reading.Written.Markdown, "\n"))
	if !ok || head != t.head || len(lines) != len(read.Children)-1 {
		return nil, "", nil, false
	}
	at := 0
	for _, line := range lines {
		starts = append(starts, at)
		at += len(line) + 1
	}
	return read.Children[1:], strings.Join(lines, "\n"), starts, true
}
