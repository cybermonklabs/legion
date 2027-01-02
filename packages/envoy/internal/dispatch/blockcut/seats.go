package blockcut

import (
	"bytes"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

// seats finds where the paragraphs of a block stand in its text, as whole paragraphs. It compares
// letters alone. Letters that no value, no entity and no line break can part in the text stand there at
// least as often as in the nodes, in the same order. So if they stand as often, the n-th place in the
// nodes is the n-th place in the text. The editor's code refuses a place whose text reads otherwise.
type seats struct {
	text   string
	each   []*paragraph
	starts []int
	nodes  []byte
	source []byte
	// marks are the bytes of the text with each letterStep-th letter of the source.
	marks []int
	// parted are the places in the letters of the nodes at which the text may have more letters.
	parted []int
}

const (
	// mayPart are the characters of a text that may be written with letters, or that the letters of the
	// text hold as a place between two cells or two lines.
	mayPart = "&|\n\r"
	apart   = 0
	// fewLetters is at most 63, the longest text that bytes.Index looks for with vector instructions.
	fewLetters = 60
	often      = 500
	letterStep = 1 << 10
)

func inSource(char byte) bool { return isLetter[char] || char == '\n' || char == '|' }

func (s *search) seatsOf() *seats {
	if s.seats != nil {
		return s.seats
	}
	text := s.text.text
	out := &seats{text: text, each: s.paragraphs().each, nodes: make([]byte, 0, len(text)), source: make([]byte, 0, len(text))}
	var walk func(node *pmdoc.Node)
	walk = func(node *pmdoc.Node) {
		if len(out.starts) < len(out.each) && out.each[len(out.starts)].node == node {
			out.starts = append(out.starts, len(out.nodes))
		}
		if node.Type == "text" {
			out.addText(node)
			return
		}
		for _, child := range node.Children {
			walk(child)
		}
		out.nodes = append(out.nodes, apart)
	}
	walk(s.block)
	for index := range len(text) {
		char := text[index]
		if !inSource(char) {
			continue
		}
		if len(out.source)%letterStep == 0 {
			out.marks = append(out.marks, index)
		}
		if !isLetter[char] {
			char = apart
		}
		out.source = append(out.source, char)
	}
	s.seats = out
	return out
}

func (s *seats) addText(node *pmdoc.Node) {
	plain := isPlain(node)
	if !plain {
		s.parted = append(s.parted, len(s.nodes))
	}
	rest := node.Text
	for end := strings.IndexAny(rest, mayPart); end >= 0; end = strings.IndexAny(rest, mayPart) {
		s.nodes = onlyLetters(s.nodes, rest[:end])
		s.parted, rest = append(s.parted, len(s.nodes)), rest[end+1:]
	}
	s.nodes = onlyLetters(s.nodes, rest)
	if !plain {
		s.parted = append(s.parted, len(s.nodes))
	}
}

// isPlain says whether a text node's letters stand in the text with nothing else of the node between.
func isPlain(node *pmdoc.Node) bool {
	return node.Type == "text" && !slices.ContainsFunc(node.Marks, func(mark pmdoc.Mark) bool {
		return mark.Type != "strong" && mark.Type != "emphasis" && mark.Type != "strike_through" && mark.Type != "inlineCode"
	})
}

func everyPlace(text, letters []byte) []int {
	var out []int
	for at := 0; len(out) <= often; {
		next := bytes.Index(text[at:], letters)
		if next < 0 {
			break
		}
		out = append(out, at+next)
		at += next + 1
	}
	return out
}

func (s *seats) twins(letters []byte) (nodes, source []int) {
	if len(letters) == 0 {
		return nil, nil
	}
	nodes, source = everyPlace(s.nodes, letters), everyPlace(s.source, letters)
	if len(nodes) != len(source) || len(nodes) > often || slices.ContainsFunc(nodes, func(at int) bool {
		next, _ := slices.BinarySearch(s.parted, at+1)
		return next < len(s.parted) && s.parted[next] < at+len(letters)
	}) {
		return nil, nil
	}
	return nodes, source
}

func (s *seats) byteOf(letter int) int {
	if letter/letterStep >= len(s.marks) {
		return len(s.text)
	}
	index := s.marks[letter/letterStep]
	for left := letter % letterStep; index < len(s.text); index++ {
		if !inSource(s.text[index]) {
			continue
		}
		if left == 0 {
			break
		}
		left--
	}
	return index
}

func (s *seats) lettersBefore(at int) int {
	mark, found := slices.BinarySearch(s.marks, at)
	if !found {
		mark--
	}
	if mark < 0 {
		return 0
	}
	letter := mark * letterStep
	for index := s.marks[mark]; index < at; index++ {
		if inSource(s.text[index]) {
			letter++
		}
	}
	return letter
}

func (s *seats) firstLetter(index int) (int, bool) {
	p := s.each[index]
	first := 0
	for _, r := range p.runs {
		if r.node.Type != "text" || first > 0 && !isPlain(r.node) {
			break
		}
		if first = r.letters.End; !isPlain(r.node) {
			break
		}
	}
	text := p.letters[:first]
	if end := strings.IndexAny(text, mayPart); end >= 0 {
		text = text[:end]
	}
	letters := onlyLetters(nil, text)
	nodes, source := s.twins(letters[:min(len(letters), fewLetters)])
	at := slices.Index(nodes, s.starts[index])
	if at < 0 {
		return 0, false
	}
	return s.byteOf(source[at]), true
}

// beside gives the paragraphs that may hold a change of the text, by the letters next to it in its line.
func (s *seats) beside(change, line textparts.Range) []int {
	type piece struct{ at, letter, size int }
	var pieces []piece
	letter, joined := s.lettersBefore(line.Start), false
	for at := line.Start; at < line.End; at++ {
		switch char := s.text[at]; {
		case isLetter[char] && joined:
			pieces[len(pieces)-1].size++
			letter++
		case isLetter[char]:
			pieces, joined = append(pieces, piece{at, letter, 1}), true
			letter++
		case char == '|':
			letter, joined = letter+1, false
		case char > ' ':
			joined = false
		}
	}
	far := func(p piece) int { return max(p.at-change.End, change.Start-p.at, 0) }
	slices.SortStableFunc(pieces, func(a, b piece) int { return far(a) - far(b) })
	var found []int
	for _, one := range pieces[:min(len(pieces), 8)] {
		nodes, source := s.twins(s.source[one.letter:][:min(one.size, fewLetters)])
		at := slices.Index(source, one.letter)
		if at < 0 {
			continue
		}
		index, is := slices.BinarySearch(s.starts, nodes[at])
		if !is {
			index--
		}
		if index >= 0 && !slices.Contains(found, index) {
			found = append(found, index)
		}
	}
	return found
}

func (s *search) seatOf(index int) (textparts.Range, bool) {
	seats := s.seatsOf()
	first, ok := seats.firstLetter(index)
	if !ok {
		return textparts.Range{}, false
	}
	return s.textOf(seats.each[index], first)
}

func whole(p *paragraph, text textparts.Range, parts ...textparts.Part) (stretch, bool) {
	return stretch{
		p: p, letters: textparts.Range{End: len(p.letters)}, text: text, paragraph: text,
		starts: true, ends: true, changes: 1, parts: parts,
	}, len(p.runs) > 0
}

func (s *search) seatOfText(next string, part textparts.Part, from int) (stretch, bool) {
	if !s.nested {
		return whole(s.paragraphs().each[0], textparts.Range{End: len(s.text.text)}, part)
	}
	seats := s.seatsOf()
	for _, index := range seats.beside(part.Stored, s.lineOfText(part.Stored.Start)) {
		place, ok := s.seatOf(index)
		if !ok || part.Stored.Start < place.Start {
			continue
		}
		if moved, ok := s.movedLeft(next, part, max(from, place.Start), place.End); ok {
			return whole(seats.each[index], place, moved)
		}
	}
	return stretch{}, false
}

func (s *search) seatOfNodes(change pmdoc.Range) (stretch, bool) {
	if !s.nested {
		return whole(s.edited, textparts.Range{End: len(s.text.text)})
	}
	seats := s.seatsOf()
	index := slices.IndexFunc(seats.each, func(p *paragraph) bool { return p.holds(change) })
	if index < 0 {
		return stretch{}, false
	}
	place, ok := s.seatOf(index)
	if !ok {
		return stretch{}, false
	}
	return whole(seats.each[index], place)
}
