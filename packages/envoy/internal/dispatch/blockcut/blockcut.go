// Package blockcut finds the stretch of a long paragraph that holds a change, so that the document
// editor's code reads and writes that stretch and not the whole block. It compares letters and knows
// little of Markdown: a stretch ends with its paragraph, or at a blank whose neighbours stand once in
// the block's nodes, once in its text, and in no attribute. Letters, digits and commas are neighbours:
// another sign can be one that the text alone holds. What it answers is a guess. The editor's code decides
// whether the stretch reads and writes alone as it does in its block.
//
// The words between two blanks read alone as they read in the paragraph only where a backslash stands
// before each sign of it that could pair with another one. The editor's code writes paragraphs of at
// least Large bytes so, and a server remembers such a text by its Sum. In any other paragraph a stretch
// is the whole of it.
package blockcut

import (
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	units "github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

// Cut is a stretch of one paragraph of a block. Content is a paragraph that holds its nodes alone.
// Start is the place of the paragraph's content, counted as ProseMirror counts with the block at 0,
// Inner is the stretch in that content, and Text the same stretch in the block's text, in bytes.
// Starts and Ends say that the stretch begins or ends with its paragraph: where it does not, its first
// or last character is a blank. Nested says that the paragraph stands inside the block, and Cell that
// it stands in a cell of a table. The stretch holds the changes from First to the one before Last, of
// those given.
//
// Paragraph is the whole paragraph in the block's text, and Marks are the types of the marks in the
// rest of it.
type Cut struct {
	Content                    *pmdoc.Node
	Start                      int
	Inner                      pmdoc.Range
	Text, Paragraph            textparts.Range
	Starts, Ends, Nested, Cell bool
	Marks                      []string
	First, Last                int
}

// OfUpload answers the stretches that hold changes of the block's text, given in order as the bytes
// that they replace. everyEscape says of a paragraph whether its text has every backslash. ok is false
// where a change stands in no stretch.
func OfUpload(block *pmdoc.Node, text string, everyEscape func(paragraph textparts.Range) bool, changes []textparts.Range) (cuts []Cut, ok bool) {
	b := blockOf(block, text, everyEscape)
	for _, change := range changes {
		first, starts := b.borderOfText(change.Start-1, -1)
		last, ends := b.borderOfText(change.End, 1)
		s, found := b.stretchOf(first, last, starts, ends)
		if !found || change.Start < s.first.text || change.End > s.last.text || b.nested && strings.Contains(text[change.Start:change.End], "\n") || !b.add(s) {
			return nil, false
		}
	}
	return b.answer()
}

// OfEdit answers the stretches that hold changes of the block's nodes, given in order as the places
// that they replace, counted as ProseMirror counts with the block at 0. everyEscape says of a paragraph
// whether its text has every backslash. ok is false where a change stands in no stretch.
func OfEdit(block *pmdoc.Node, text string, everyEscape func(paragraph textparts.Range) bool, changes []pmdoc.Range) (cuts []Cut, ok bool) {
	b := blockOf(block, text, everyEscape)
	for _, change := range changes {
		p, from, to := b.lettersAt(change)
		if p == nil {
			return nil, false
		}
		first, starts := b.borderOfLetters(from-1, -1)
		last, ends := b.borderOfLetters(to, 1)
		first.in, last.in = p, p
		if s, found := b.stretchOf(first, last, starts, ends); !found || !b.add(s) {
			return nil, false
		}
	}
	return b.answer()
}

const (
	mostBlanks  = 64
	wordsBeside = 24
	leaf        = "\ufffc"
)

type block struct {
	text        string
	everyEscape func(paragraph textparts.Range) bool
	nested      bool
	letters     string
	values      string
	paragraphs  []*paragraph
	runs        []run
	cuts        []stretch
}

type paragraph struct {
	node    *pmdoc.Node
	start   int
	size    int
	letters textparts.Range
	inCell  bool
	broken  bool
}

type run struct {
	in      *paragraph
	node    *pmdoc.Node
	unit    int
	letters textparts.Range
}

type border struct {
	in                  *paragraph
	unit, letters, text int
}

type stretch struct {
	paragraph    textparts.Range
	first, last  border
	starts, ends bool
	changes      int
}

func blockOf(node *pmdoc.Node, text string, everyEscape func(paragraph textparts.Range) bool) *block {
	b := &block{text: text, everyEscape: everyEscape, nested: node.Type != "paragraph"}
	var letters, values strings.Builder
	value := func(text string) {
		values.WriteString(text)
		values.WriteString("\n")
	}
	pmdoc.Walk(node, func(node *pmdoc.Node) bool {
		for text := range node.Strings() {
			value(text)
		}
		for _, mark := range node.Marks {
			for text := range mark.Strings() {
				value(text)
			}
		}
		return true
	})
	var walk func(node *pmdoc.Node, at int, inCell bool)
	walk = func(node *pmdoc.Node, at int, inCell bool) {
		if node.Type == "paragraph" {
			b.addParagraph(&letters, node, at+1, inCell)
			return
		}
		if node.Type == "text" {
			value(node.Text)
		}
		at++
		for _, child := range node.Children {
			walk(child, at, strings.HasPrefix(node.Type, "table_"))
			at += pmdoc.SizeOf(child)
		}
	}
	walk(node, 0, false)
	b.letters, b.values = letters.String(), values.String()
	return b
}

func (b *block) addParagraph(letters *strings.Builder, node *pmdoc.Node, start int, inCell bool) {
	p := &paragraph{node: node, start: start, inCell: inCell, letters: textparts.Range{Start: letters.Len()}}
	for _, child := range node.Children {
		words := child.Text
		if child.Type != "text" {
			words = leaf
		}
		p.broken = p.broken || child.Type == "hardbreak" || strings.Contains(words, "\n")
		r := run{in: p, node: child, unit: p.size, letters: textparts.Range{Start: letters.Len()}}
		letters.WriteString(words)
		r.letters.End = letters.Len()
		b.runs = append(b.runs, r)
		p.size += pmdoc.SizeOf(child)
	}
	p.letters.End = letters.Len()
	letters.WriteString("\n")
	b.paragraphs = append(b.paragraphs, p)
}

func (b *block) lettersAt(change pmdoc.Range) (p *paragraph, from, to int) {
	for _, one := range b.paragraphs {
		if change.From >= one.start && change.To <= one.start+one.size {
			return one, b.letterAt(one, change.From-one.start), b.letterAt(one, change.To-one.start)
		}
	}
	return nil, 0, 0
}

func (b *block) letterAt(p *paragraph, unit int) int {
	at := p.letters.Start
	for _, r := range b.runs {
		if r.in == p && r.unit <= unit {
			at = r.byteAt(unit - r.unit)
		}
	}
	return at
}

func (r run) byteAt(unit int) int {
	if r.node.Type != "text" {
		if unit > 0 {
			return r.letters.End
		}
		return r.letters.Start
	}
	head, _ := units.HeadUnits16(r.node.Text, unit)
	return r.letters.Start + len(head)
}

func (b *block) plainRun(at int) (run, bool) {
	index := sort.Search(len(b.runs), func(index int) bool { return b.runs[index].letters.End > at })
	if index == len(b.runs) {
		return run{}, false
	}
	r := b.runs[index]
	return r, r.letters.Start < at && at < r.letters.End-1 && r.node.Type == "text" && len(r.node.Marks) == 0
}

func (b *block) borderOfText(from, step int) (found border, ok bool) {
	blanks(b.text, from, step, func(at int) bool {
		place, stands := b.placeOf(at, b.text, b.letters, textparts.Range{End: len(b.text)})
		if !stands {
			return false
		}
		found, ok = b.borderAt(place, at)
		return ok
	})
	return found, ok
}

func (b *block) borderOfLetters(from, step int) (found border, ok bool) {
	blanks(b.letters, from, step, func(at int) bool {
		r, plain := b.plainRun(at)
		if !plain {
			return false
		}
		place, stands := b.placeOf(at, b.letters, b.text, r.letters)
		if !stands {
			return false
		}
		found, ok = b.borderAt(at, place)
		return ok
	})
	return found, ok
}

func (b *block) borderAt(letters, text int) (border, bool) {
	r, plain := b.plainRun(letters)
	if !plain {
		return border{}, false
	}
	return border{in: r.in, unit: r.unit + units.Units16(b.letters[r.letters.Start:letters]), letters: letters, text: text}, true
}

func blanks(text string, from, step int, found func(at int) bool) {
	tried := 0
	for at := from; at > 0 && at < len(text)-1 && text[at] != '\n' && tried < mostBlanks; at += step {
		if text[at] != ' ' {
			continue
		}
		if tried++; found(at) {
			return
		}
	}
}

func (b *block) placeOf(at int, own, other string, within textparts.Range) (place int, ok bool) {
	from, to := at, at
	for from > within.Start && at-from < wordsBeside {
		char, size := utf8.DecodeLastRuneInString(own[within.Start:from])
		if !inWords(char) {
			break
		}
		from -= size
	}
	for to < within.End && to-at < wordsBeside {
		char, size := utf8.DecodeRuneInString(own[to:within.End])
		if !inWords(char) {
			break
		}
		to += size
	}
	for from < at && own[from] == ' ' {
		from++
	}
	for to > at+1 && own[to-1] == ' ' {
		to--
	}
	key := own[from:to]
	if strings.TrimSpace(key) == "" || strings.Index(own, key) != from || strings.Contains(own[from+1:], key) || strings.Contains(b.values, key) {
		return 0, false
	}
	place = strings.Index(other, key)
	return place + at - from, place >= 0 && !strings.Contains(other[place+1:], key)
}

func inWords(char rune) bool {
	return char == ' ' || char == ',' || unicode.IsLetter(char) || unicode.IsDigit(char)
}

func (b *block) stretchOf(first, last border, starts, ends bool) (stretch, bool) {
	p := first.in
	switch {
	case p == nil && last.in != nil:
		p = last.in
	case p == nil && !b.nested:
		p = b.paragraphs[0]
	}
	if p == nil || p.size == 0 || last.in != nil && last.in != p {
		return stretch{}, false
	}
	near := first.text
	if !starts {
		near = last.text
	}
	if !starts && !ends && b.nested {
		if near = b.firstLetters(p); near < 0 {
			return stretch{}, false
		}
	}
	whole, ok := b.textOf(p, near)
	if !ok {
		return stretch{}, false
	}
	if !b.everyEscape(whole) {
		starts, ends = false, false
	}
	if !starts {
		first = border{in: p, letters: p.letters.Start, text: whole.Start}
	}
	if !ends {
		last = border{in: p, unit: p.size, letters: p.letters.End, text: whole.End}
	}
	return stretch{paragraph: whole, first: first, last: last, starts: !starts, ends: !ends, changes: 1}, first.unit <= last.unit && first.text <= last.text
}

func (b *block) add(s stretch) bool {
	if before := len(b.cuts) - 1; before >= 0 && b.cuts[before].last.text >= s.first.text {
		return b.cuts[before].join(s)
	}
	b.cuts = append(b.cuts, s)
	return true
}

func (b *block) firstLetters(p *paragraph) int {
	first := p.node.Children[0]
	if first.Type != "text" || len(first.Marks) > 0 {
		return -1
	}
	at := p.letters.Start
	place, ok := b.placeOf(at, b.letters, b.text, textparts.Range{Start: at, End: at + len(first.Text)})
	if !ok {
		return -1
	}
	return place
}

var beforeAParagraph = regexp.MustCompile(`^(?:[ >]|[-*+] |[0-9]+[.)] |\[[ xX]\] )*`)

func (b *block) textOf(p *paragraph, near int) (whole textparts.Range, ok bool) {
	if !b.nested {
		return textparts.Range{End: len(b.text)}, true
	}
	if p.broken {
		return textparts.Range{}, false
	}
	start, end := strings.LastIndexByte(b.text[:near], '\n')+1, len(b.text)
	if line := strings.IndexByte(b.text[near:], '\n'); line >= 0 {
		end = near + line
	}
	if p.inCell {
		start, end = start+pipeBefore(b.text[start:near]), near+pipeFrom(b.text[near:end])
		text := strings.TrimLeft(b.text[start:end], " ")
		start = end - len(text)
		return textparts.Range{Start: start, End: start + len(strings.TrimRight(text, " "))}, true
	}
	start += len(beforeAParagraph.FindString(b.text[start:end]))
	return textparts.Range{Start: start, End: end}, start <= near
}

func pipeBefore(text string) int {
	after := 0
	for at := 0; at < len(text); at++ {
		switch text[at] {
		case '\\':
			at++
		case '|':
			after = at + 1
		}
	}
	return after
}

func pipeFrom(text string) int {
	for at := 0; at < len(text); at++ {
		switch text[at] {
		case '\\':
			at++
		case '|':
			return at
		}
	}
	return len(text)
}

func (s *stretch) join(next stretch) bool {
	if s.first.in != next.first.in {
		return false
	}
	if next.first.text < s.first.text {
		s.first, s.starts = next.first, next.starts
	}
	if next.last.text > s.last.text {
		s.last, s.ends = next.last, next.ends
	}
	s.changes++
	return true
}

func (b *block) answer() ([]Cut, bool) {
	out := make([]Cut, len(b.cuts))
	at := 0
	for index, s := range b.cuts {
		p := s.first.in
		c := Cut{
			Start: p.start, Inner: pmdoc.Range{From: s.first.unit, To: s.last.unit},
			Text: textparts.Range{Start: s.first.text, End: s.last.text}, Paragraph: s.paragraph,
			Starts: s.starts, Ends: s.ends, Nested: b.nested, Cell: p.inCell, First: at, Last: at + s.changes,
			Marks: b.marksAround(p, textparts.Range{Start: s.first.letters, End: s.last.letters}),
		}
		if !s.ends {
			c.Inner.To++
			c.Text.End++
		}
		content, err := pmdoc.InlineIn(p.node, c.Inner)
		if err != nil {
			return nil, false
		}
		c.Content = &pmdoc.Node{Type: p.node.Type, Children: content}
		out[index], at = c, c.Last
	}
	return out, true
}
