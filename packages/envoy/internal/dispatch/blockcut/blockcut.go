// Package blockcut finds the stretch of a long block that holds a change, so that the document
// editor's code reads and writes that stretch and not the whole block. It compares letters and knows
// little of Markdown. What it answers is a guess: the editor's code decides whether the stretch reads
// and writes alone as it does in its block.
//
// A stretch is a whole paragraph of a list, a quotation or a table, or some words of a long paragraph.
// Words end with their paragraph, or at a blank with the same letters beside it in the block's nodes
// and in its text, which stand only once in each.
//
// The words between two blanks read alone as they read in the paragraph only where a backslash stands
// before each sign of it that could pair with another one. The editor's code writes paragraphs of at
// least Large bytes so, and a server remembers such a text by its Sum. In any other paragraph a stretch
// is the whole of it.
package blockcut

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

// Cut is a stretch of one paragraph of a block. Content is a paragraph that holds its nodes alone.
// Start is the place of the paragraph's content, counted as ProseMirror counts with the block at 0,
// Inner is the stretch in that content, and Text the same stretch in the block's text, in bytes.
// Starts and Ends say that the stretch begins or ends with its paragraph: where it does not, its first
// or last character is a blank. Nested says that the paragraph stands inside the block, and Seat where.
//
// The stretch holds the changes from First to the one before Last, of those given. Sent is its text
// with the changes of an upload.
//
// Paragraph is the whole paragraph in the block's text, and Marks are the types of the marks in the
// rest of it.
type Cut struct {
	Content              *pmdoc.Node
	Start                int
	Inner                pmdoc.Range
	Text, Paragraph      textparts.Range
	Starts, Ends, Nested bool
	Seat                 Seat
	Sent                 string
	Marks                []string
	First, Last          int
}

// Seat is where a paragraph stands in its block. It decides what its first and last letters may be.
type Seat string

const (
	// Line is a line of its own.
	Line Seat = "line"
	// Cell is a cell of a table.
	Cell Seat = "cell"
	// Item is the first line of a list item.
	Item Seat = "item"
	// OpenTask is the first line of a list item with an empty box.
	OpenTask Seat = "open task"
	// DoneTask is the first line of a list item with a ticked box.
	DoneTask Seat = "done task"
)

// Ends says where a stretch may end beside the ends of its paragraph.
type Ends int

const (
	// Anywhere is a blank in plain words, or in words whose one mark is bold, italic, struck through or
	// a link.
	Anywhere Ends = iota
	// InPlainWords is a blank in words without a mark.
	InPlainWords
	// AtParagraphs is nowhere else.
	AtParagraphs
)

// ownCost is the size in bytes of the text that costs the editor's code as much as one more stretch does.
const ownCost = 256

// OfUpload answers the stretches that hold the changed parts of the block's text, given in order, where
// next is its new text. everyEscape says of a paragraph whether its text has every backslash. ok is
// false where a part stands in no stretch, and where there are too many of them.
func OfUpload(block *pmdoc.Node, text, next string, everyEscape func(paragraph textparts.Range) bool, ends Ends, parts []textparts.Part) (cuts []Cut, ok bool) {
	s := searchOf(block, text, everyEscape, ends)
	from, most := 0, 4+len(text)/(2*ownCost)
	for _, part := range parts {
		found, ok := s.ofPart(next, part, from)
		if !ok || !s.add(found) || len(s.found) > most {
			return nil, false
		}
		from = part.Stored.End
	}
	return s.answer(next)
}

// OfEdit answers the stretches that hold changes of the block's nodes, given in order as the places
// that they replace, counted as ProseMirror counts with the block at 0. everyEscape says of a paragraph
// whether its text has every backslash. ok is false where a change stands in no stretch.
func OfEdit(block *pmdoc.Node, text string, everyEscape func(paragraph textparts.Range) bool, ends Ends, changes []pmdoc.Range) (cuts []Cut, ok bool) {
	s := searchOf(block, text, everyEscape, ends)
	for _, change := range changes {
		found, ok := s.ofNodes(change)
		if !ok || !s.add(found) {
			return nil, false
		}
	}
	return s.answer("")
}

// Elsewhere answers where the stretches of a block may end instead, after the editor's code refused
// these. ok is false where the whole block is next.
func Elsewhere(cuts []Cut, ends Ends) (next Ends, ok bool) {
	marked := func(words []*pmdoc.Node, at int) bool { return len(words) > 0 && len(words[at].Marks) > 0 }
	if ends == Anywhere && slices.ContainsFunc(cuts, func(cut Cut) bool {
		words := cut.Content.Children
		return !cut.Starts && marked(words, 0) || !cut.Ends && marked(words, len(words)-1)
	}) {
		return InPlainWords, true
	}
	return AtParagraphs, ends != AtParagraphs && slices.ContainsFunc(cuts, func(cut Cut) bool {
		return cut.Nested && !(cut.Starts && cut.Ends)
	})
}

// Smaller says whether the stretches are so much smaller than the block's text that reading them alone
// saves something.
func Smaller(text string, cuts []Cut) bool {
	size := 0
	for _, cut := range cuts {
		size += ownCost + cut.Text.End - cut.Text.Start
	}
	return 2*size <= len(text)
}

type search struct {
	block       *pmdoc.Node
	text        *seeker
	everyEscape func(paragraph textparts.Range) bool
	escaped     map[textparts.Range]bool
	ends        Ends
	nested      bool
	every       *paragraphs
	edited      *paragraph
	values      *seeker
	letters     *letters
	seats       *seats
	found       []stretch
}

type stretch struct {
	p                        *paragraph
	letters, text, paragraph textparts.Range
	starts, ends             bool
	changes                  int
	parts                    []textparts.Part
}

func searchOf(block *pmdoc.Node, text string, everyEscape func(paragraph textparts.Range) bool, ends Ends) *search {
	return &search{
		block: block, text: &seeker{text: text}, everyEscape: everyEscape, escaped: map[textparts.Range]bool{},
		ends: ends, nested: block.Type != "paragraph",
	}
}

func (s *search) ofPart(next string, part textparts.Part, from int) (stretch, bool) {
	if s.nested && strings.Contains(s.text.text[part.Stored.Start:part.Stored.End]+next[part.New.Start:part.New.End], "\n") {
		return stretch{}, false
	}
	line := s.lineOfText(part.Stored.Start)
	return s.stretchOf(line.End-line.Start >= Large,
		func() (stretch, bool) { return s.wordsOfText(next, part, from) },
		func() (stretch, bool) { return s.seatOfText(next, part, from) })
}

func (s *search) ofNodes(change pmdoc.Range) (stretch, bool) {
	p := s.paragraphOf(change)
	if p == nil {
		return stretch{}, false
	}
	return s.stretchOf(len(p.letters) >= Large,
		func() (stretch, bool) { return s.wordsOfNodes(p, change) },
		func() (stretch, bool) { return s.seatOfNodes(change) })
}

func (s *search) stretchOf(long bool, words, whole func() (stretch, bool)) (stretch, bool) {
	some := s.ends != AtParagraphs
	if !s.nested {
		some = some && s.hasEveryEscape(textparts.Range{End: len(s.text.text)})
		long = true
	}
	if some && long {
		if found, ok := words(); ok && s.hasEveryEscape(found.paragraph) {
			return found, true
		}
	}
	own, ok := whole()
	if !ok || !some || !s.nested || !s.hasEveryEscape(own.paragraph) {
		return own, ok
	}
	if found, ok := words(); ok && found.p.start == own.p.start && found.paragraph == own.paragraph {
		return found, true
	}
	return own, true
}

func (s *search) hasEveryEscape(paragraph textparts.Range) bool {
	has, asked := s.escaped[paragraph]
	if !asked {
		has = s.everyEscape(paragraph)
		s.escaped[paragraph] = has
	}
	return has
}

func (s *search) add(next stretch) bool {
	for last := len(s.found) - 1; last >= 0 && s.found[last].text.End > next.text.Start; last-- {
		if !s.found[last].join(next) {
			return false
		}
		next, s.found = s.found[last], s.found[:last]
	}
	s.found = append(s.found, next)
	return true
}

func (s *stretch) join(next stretch) bool {
	if s.p.start != next.p.start || next.letters.End < s.letters.End || next.text.End < s.text.End ||
		next.text.Start < s.text.Start && next.letters.Start > s.letters.Start {
		return false
	}
	if next.text.Start < s.text.Start {
		s.letters.Start, s.text.Start, s.starts = next.letters.Start, next.text.Start, next.starts
	}
	s.letters.End, s.text.End, s.ends = next.letters.End, next.text.End, next.ends
	s.changes += next.changes
	s.parts = append(s.parts, next.parts...)
	return true
}

func (s *search) answer(next string) ([]Cut, bool) {
	out := make([]Cut, len(s.found))
	at := 0
	for index, found := range s.found {
		p := found.p
		c := Cut{
			Start: p.start, Inner: pmdoc.Range{From: p.unitsAt(found.letters.Start), To: p.unitsAt(found.letters.End)},
			Text: found.text, Paragraph: found.paragraph,
			Starts: found.starts, Ends: found.ends, Nested: s.nested, Seat: p.seat, First: at, Last: at + found.changes,
			Marks: p.marksAround(found.letters),
		}
		content, err := pmdoc.InlineIn(p.node, c.Inner)
		if err != nil {
			return nil, false
		}
		c.Content = &pmdoc.Node{Type: p.node.Type, Children: content}
		if found.parts != nil {
			c.Sent = withParts(s.text.text, next, found.text, found.parts)
		}
		out[index], at = c, c.Last
	}
	return out, true
}

func withParts(stored, next string, within textparts.Range, parts []textparts.Part) string {
	var out strings.Builder
	at := within.Start
	for _, part := range parts {
		out.WriteString(stored[at:part.Stored.Start])
		out.WriteString(next[part.New.Start:part.New.End])
		at = part.Stored.End
	}
	out.WriteString(stored[at:within.End])
	return out.String()
}
