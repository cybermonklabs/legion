package pmdoc

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

type textForm int

const (
	textWritten textForm = iota
	textNormalized
)

type scannedPiece struct {
	textblock *Node
	within    *Node
	at        int
	block     int
	start     int
}

type heldText struct {
	textblocks []scannedPiece
	blocks     []blockSpan
	across     bool
}

type textScan struct {
	form    textForm
	needle  []byte
	borders []int
	matched int
	offset  int
	started bool
	apart   bool
	space   bool
	piece   scannedPiece
	entered bool
	pieces  []scannedPiece
	head    int
	held    heldText
}

func newTextScan(form textForm, needle string) *textScan {
	return &textScan{form: form, needle: []byte(needle), borders: bordersOf([]byte(needle))}
}

func (s *textScan) restart() {
	s.matched, s.started = 0, false
}

func (s *textScan) enter(piece scannedPiece) {
	s.piece, s.entered, s.apart = piece, false, true
}

func (s *textScan) nodeOf(piece scannedPiece) {
	s.enter(piece)
	s.node(piece, piece.within)
}

func (s *textScan) node(piece scannedPiece, node *Node) {
	countTreeWork(1)
	if node.Type == "text" {
		s.text(node.Text)
		return
	}
	s.apart = true
	textblock := isTextblock(node.Type)
	if textblock {
		inside := piece
		inside.textblock = node
		s.enter(inside)
	}
	for _, child := range node.Children {
		s.node(piece, child)
	}
	s.apart = true
	if textblock {
		s.enter(piece)
	}
}

func (s *textScan) text(value string) {
	value = shownText(value)
	if s.form == textNormalized {
		s.normalized(value)
	} else {
		s.written(value)
	}
}

func (s *textScan) written(value string) {
	s.begin(s.apart)
	s.apart = false
	s.write(value)
}

func (s *textScan) normalized(value string) {
	s.space = s.space || s.apart
	s.apart = false
	for value != "" {
		end := strings.IndexFunc(value, unicode.IsSpace)
		if end == 0 {
			s.space = true
			value = strings.TrimLeftFunc(value, unicode.IsSpace)
			continue
		}
		if end < 0 {
			end = len(value)
		}
		s.begin(s.space)
		s.space = false
		s.write(value[:end])
		value = value[end:]
	}
}

func (s *textScan) begin(apart bool) {
	apart = apart && s.started
	s.started = true
	if !s.entered {
		s.entered = true
		s.piece.start = s.offset
		if apart {
			s.piece.start++
		}
		for s.head+1 < len(s.pieces) && s.pieces[s.head+1].start <= s.offset+1-len(s.needle) {
			s.head++
		}
		if s.head > len(s.pieces)/2 {
			s.pieces = s.pieces[:copy(s.pieces, s.pieces[s.head:])]
			s.head = 0
		}
		s.pieces = append(s.pieces, s.piece)
	}
	if apart {
		s.step(' ')
	}
}

func (s *textScan) write(value string) {
	for at := 0; at < len(value); at++ {
		if s.matched == 0 {
			skip := strings.IndexByte(value[at:], s.needle[0])
			if skip < 0 {
				s.offset += len(value) - at
				return
			}
			at += skip
			s.offset += skip
		}
		s.step(value[at])
	}
}

func (s *textScan) step(char byte) {
	s.offset++
	for s.matched > 0 && char != s.needle[s.matched] {
		s.matched = s.borders[s.matched-1]
	}
	if char == s.needle[s.matched] {
		s.matched++
	}
	if s.matched == len(s.needle) {
		s.hold()
		s.matched = s.borders[s.matched-1]
	}
}

func (s *textScan) hold() {
	live, from := s.pieces[s.head:], s.offset-len(s.needle)
	last := live[len(live)-1]
	first := live[sort.Search(len(live), func(index int) bool { return live[index].start > from })-1]
	held := &s.held
	if at := len(held.blocks) - 1; at >= 0 && first.block < held.blocks[at].end {
		held.blocks[at].end = max(held.blocks[at].end, last.block+1)
	} else {
		held.blocks = append(held.blocks, blockSpan{first: first.block, end: last.block + 1})
	}
	if first.textblock == nil || first.start != last.start {
		held.across = true
		return
	}
	if at := len(held.textblocks) - 1; at < 0 || held.textblocks[at].start != first.start {
		held.textblocks = append(held.textblocks, first)
	}
}

func shownText(value string) string {
	value = nulAsReplacement(value)
	if utf8.ValidString(value) {
		return value
	}
	return string([]rune(value))
}

type blockText struct {
	value string
	held  bool
}

func (form textForm) read(block *Node) blockText {
	var joined blockText
	var out *strings.Builder
	apart := false
	var read func(node *Node)
	read = func(node *Node) {
		countTreeWork(1)
		if node.Type != "text" {
			apart = true
			for _, child := range node.Children {
				read(child)
			}
			apart = true
			return
		}
		value := shownText(node.Text)
		if !joined.held {
			joined, apart = blockText{value: value, held: true}, false
			return
		}
		if out == nil {
			out = &strings.Builder{}
			out.WriteString(joined.value)
		}
		if apart {
			out.WriteByte(' ')
		}
		apart = false
		out.WriteString(value)
	}
	read(block)
	if out != nil {
		joined.value = out.String()
	}
	if form == textNormalized {
		joined.value = normalizedText(joined.value)
		joined.held = joined.value != ""
	}
	return joined
}

func normalizedText(value string) string {
	space := true
	for _, char := range value {
		if !unicode.IsSpace(char) {
			space = false
			continue
		}
		if space || char != ' ' {
			return strings.Join(strings.Fields(value), " ")
		}
		space = true
	}
	return strings.TrimSuffix(value, " ")
}
