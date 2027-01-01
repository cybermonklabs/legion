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

// scannedPiece is a text that a scan goes through. It stands in the node within, which begins at the
// place at and, where it is an item, is one of list's.
type scannedPiece struct {
	textblock *Node
	within    *Node
	list      *Node
	at        int
	block     int
	start     int
}

type heldText struct {
	textblocks []scannedPiece
	blocks     []blockSpan
	across     bool
}

// shownRuns reads the text that nodes show, run by run. A space parts two runs where something else than
// text stands between them.
type shownRuns struct {
	form      textForm
	apart     bool
	textblock func(*Node)
	run       func(apart bool, value string)
}

func (r *shownRuns) node(node *Node) {
	countTreeWork(1)
	if node.Type == "text" {
		r.text(shownText(node.Text))
		return
	}
	textblock := isTextblock(node.Type)
	r.apart = true
	if textblock {
		r.textblock(node)
	}
	for _, child := range node.Children {
		r.node(child)
	}
	r.apart = true
	if textblock {
		r.textblock(nil)
	}
}

func (r *shownRuns) text(value string) {
	if r.form == textWritten {
		r.run(r.apart, value)
		r.apart = false
		return
	}
	end := 0
	eachNormalRun(value, func(from, to int) {
		r.run(r.apart || from > end, value[from:to])
		r.apart, end = false, to
	})
	r.apart = r.apart || end < len(value)
}

// eachNormalRun visits the longest parts of value whose only white space is one space between two words.
// White space stands between two parts, and can stand before the first and after the last.
func eachNormalRun(value string, visit func(from, to int)) {
	from, to := -1, 0
	for at := 0; at < len(value); {
		char, width := rune(value[at]), 1
		if char >= utf8.RuneSelf {
			char, width = utf8.DecodeRuneInString(value[at:])
		}
		if !unicode.IsSpace(char) {
			if gap := value[to:at]; from >= 0 && gap != "" && gap != " " {
				visit(from, to)
				from = -1
			}
			if from < 0 {
				from = at
			}
			to = at + width
		}
		at += width
	}
	if from >= 0 {
		visit(from, to)
	}
}

type textScan struct {
	runs    shownRuns
	needle  []byte
	borders []int
	matched int
	offset  int
	started bool
	piece   scannedPiece
	entered bool
	pieces  []scannedPiece
	head    int
	held    heldText
}

func newTextScan(form textForm, needle string) *textScan {
	s := &textScan{needle: []byte(needle), borders: bordersOf([]byte(needle))}
	s.runs = shownRuns{form: form, run: s.run, textblock: func(textblock *Node) {
		piece := s.piece
		piece.textblock = textblock
		s.enter(piece)
	}}
	return s
}

func (s *textScan) restart() {
	s.matched, s.started = 0, false
}

func (s *textScan) enter(piece scannedPiece) {
	s.piece, s.entered, s.runs.apart = piece, false, true
}

func (s *textScan) run(apart bool, value string) {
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
	s.write(value)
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
	runs := shownRuns{form: form, textblock: func(*Node) {}, run: func(apart bool, value string) {
		if !joined.held {
			joined = blockText{value: value, held: true}
			return
		}
		if out == nil {
			out = &strings.Builder{}
			out.WriteString(joined.value)
		}
		if apart {
			out.WriteByte(' ')
		}
		out.WriteString(value)
	}}
	runs.node(block)
	if out != nil {
		joined.value = out.String()
	}
	return joined
}
