package blockcut

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	units "github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

const (
	leaf    = "\ufffc"
	between = "\x00"
)

type paragraph struct {
	node    *pmdoc.Node
	start   int
	size    int
	letters string
	runs    []run
	seat    Seat
	broken  bool
	seeker  *seeker
}

type run struct {
	letters textparts.Range
	node    *pmdoc.Node
	unit    int
}

func paragraphOf(node *pmdoc.Node, start int, seat Seat) *paragraph {
	p := &paragraph{node: node, start: start, seat: seat, runs: make([]run, 0, len(node.Children))}
	var letters strings.Builder
	for _, child := range node.Children {
		words := child.Text
		if child.Type != "text" {
			words = leaf
		}
		p.broken = p.broken || child.Type == "hardbreak" || strings.Contains(words, "\n")
		r := run{node: child, unit: p.size, letters: textparts.Range{Start: letters.Len()}}
		letters.WriteString(words)
		r.letters.End = letters.Len()
		p.runs = append(p.runs, r)
		p.size += pmdoc.SizeOf(child)
	}
	p.letters = letters.String()
	p.seeker = &seeker{text: p.letters}
	return p
}

func (p *paragraph) inCell() bool { return p.seat == Cell }

func (p *paragraph) holds(change pmdoc.Range) bool {
	return change.From >= p.start && change.To <= p.start+p.size
}

func (p *paragraph) runAt(at int) int {
	index, found := slices.BinarySearchFunc(p.runs, at, func(r run, at int) int { return r.letters.Start - at })
	if !found {
		index--
	}
	return index
}

func (p *paragraph) unitsAt(at int) int {
	index := p.runAt(at)
	if index < 0 {
		return 0
	}
	r := p.runs[index]
	if r.node.Type != "text" {
		if at > r.letters.Start {
			return r.unit + pmdoc.SizeOf(r.node)
		}
		return r.unit
	}
	return r.unit + units.Units16(p.letters[r.letters.Start:at])
}

func (p *paragraph) letterAt(unit int) int {
	index, found := slices.BinarySearchFunc(p.runs, unit, func(r run, unit int) int { return r.unit - unit })
	if !found {
		index--
	}
	if index < 0 {
		return 0
	}
	r := p.runs[index]
	if r.node.Type != "text" {
		if unit > r.unit {
			return r.letters.End
		}
		return r.letters.Start
	}
	head, _ := units.HeadUnits16(r.node.Text, unit-r.unit)
	return r.letters.Start + len(head)
}

var holdsBorder = []string{"strong", "emphasis", "strike_through", "link"}

func (p *paragraph) wordsAt(at int, ends Ends) (words textparts.Range, marked, ok bool) {
	index := p.runAt(at)
	if index < 0 || at >= p.runs[index].letters.End || p.runs[index].node.Type != "text" {
		return textparts.Range{}, false, false
	}
	marks := p.runs[index].node.Marks
	if len(marks) > 0 && (ends != Anywhere || len(marks) > 1 || !slices.Contains(holdsBorder, marks[0].Type)) {
		return textparts.Range{}, true, false
	}
	return p.runs[index].letters, len(marks) > 0, true
}

func (p *paragraph) marksAround(letters textparts.Range) []string {
	marks := []string{}
	for _, r := range p.runs {
		if r.letters.Start >= letters.Start && r.letters.End <= letters.End {
			continue
		}
		for _, mark := range r.node.Marks {
			if !slices.Contains(marks, mark.Type) {
				marks = append(marks, mark.Type)
			}
		}
	}
	return marks
}

func paragraphsIn(block *pmdoc.Node, position int) []*paragraph {
	var out []*paragraph
	var walk func(node, parent *pmdoc.Node, at, index int)
	walk = func(node, parent *pmdoc.Node, at, index int) {
		if node.Type == "paragraph" {
			out = append(out, paragraphOf(node, at+1, seatIn(parent, index)))
			return
		}
		at++
		for index, child := range node.Children {
			if child.Type == "text" {
				return
			}
			size := pmdoc.SizeOf(child)
			if position < 0 || position > at && position < at+size {
				walk(child, node, at, index)
			}
			at += size
		}
	}
	walk(block, nil, 0, 0)
	return out
}

func seatIn(parent *pmdoc.Node, index int) Seat {
	switch {
	case parent == nil:
		return Line
	case strings.HasPrefix(parent.Type, "table_"):
		return Cell
	case parent.Type != "list_item" || index > 0:
		return Line
	}
	if item, ok := parent.Attrs.Core.(pmdoc.ListItemAttrs); ok {
		if ticked, box := item.Checked.Get(); box && ticked {
			return DoneTask
		} else if box {
			return OpenTask
		}
	}
	return Item
}

func (s *search) paragraphOf(change pmdoc.Range) *paragraph {
	if s.edited != nil && s.edited.holds(change) {
		return s.edited
	}
	one := paragraphsIn(s.block, change.From)
	if len(one) != 1 || !one[0].holds(change) {
		return nil
	}
	s.edited = one[0]
	return s.edited
}

type paragraphs struct {
	each   []*paragraph
	starts []int
	all    *seeker
	cells  bool
}

func (s *search) paragraphs() *paragraphs {
	if s.every != nil {
		return s.every
	}
	s.every = &paragraphs{each: paragraphsIn(s.block, -1)}
	letters, at := make([]string, len(s.every.each)), 0
	for index, one := range s.every.each {
		letters[index], s.every.starts = one.letters, append(s.every.starts, at)
		at += len(one.letters) + len(between)
		s.every.cells = s.every.cells || one.inCell()
	}
	s.every.all = &seeker{text: strings.Join(letters, between)}
	return s.every
}

func lineAt(text string, at int) textparts.Range {
	line := textparts.Range{Start: strings.LastIndexByte(text[:at], '\n') + 1, End: len(text)}
	if end := strings.IndexByte(text[at:], '\n'); end >= 0 {
		line.End = at + end
	}
	return line
}

func cellAt(text string, line textparts.Range, from int) textparts.Range {
	for at := line.Start; at < line.End; at++ {
		switch {
		case text[at] == '\\':
			at++
		case text[at] != '|':
		case at < from:
			line.Start = at + 1
		default:
			line.End = at
			return line
		}
	}
	return line
}

func (s *search) lineOfText(at int) textparts.Range {
	line := lineAt(s.text.text, at)
	if s.paragraphs().cells {
		return cellAt(s.text.text, line, at)
	}
	return line
}

var beforeAParagraph = regexp.MustCompile(`^(?:[ >]|[-*+] |[0-9]+[.)] |\[[ xX]\] |\[\^[^\]]*\]: )*`)

func (s *search) textOf(p *paragraph, near int) (whole textparts.Range, ok bool) {
	text := s.text.text
	if !s.nested {
		return textparts.Range{End: len(text)}, true
	}
	if p.broken && !p.inCell() {
		return textparts.Range{}, false
	}
	whole = lineAt(text, near)
	if p.inCell() {
		whole = cellAt(text, whole, near)
		own := strings.TrimLeft(text[whole.Start:whole.End], " ")
		whole.Start = whole.End - len(own)
		whole.End = whole.Start + len(strings.TrimRight(own, " "))
	} else {
		whole.Start += len(beforeAParagraph.FindString(text[whole.Start:whole.End]))
	}
	return whole, whole.Start <= near && near <= whole.End && betweenBlanks(text, whole)
}

func betweenBlanks(text string, at textparts.Range) bool {
	return (at.Start == 0 || text[at.Start-1] == ' ' || text[at.Start-1] == '\n') &&
		(at.End == len(text) || text[at.End] == ' ' || text[at.End] == '\n')
}

func around(text string, at int, within textparts.Range, before, after int) textparts.Range {
	out := textparts.Range{Start: max(at-before, within.Start), End: min(at+after, within.End)}
	for out.Start < at && !utf8.RuneStart(text[out.Start]) {
		out.Start++
	}
	for out.End > at && out.End < len(text) && !utf8.RuneStart(text[out.End]) {
		out.End--
	}
	return out
}
