// Package textparts finds the parts of a stored text that an upload changes, so that only they are read again.
// It knows which lines make a Markdown reader read earlier or later lines differently, and answers
// that the whole text must be read wherever it cannot decide.
package textparts

import (
	"sort"
	"strings"
)

// Range is a range of bytes of one text, End excluded.
type Range struct{ Start, End int }

// Block is one top-level block of a stored text, and its kind by the name of its node type.
// It starts at the start of a line and ends before the empty lines after it, and no two blocks of a
// text start at one place.
type Block struct {
	Range
	Kind string
}

// Part is one part to read: where it stands in the stored text, and in the new one.
type Part struct{ Stored, New Range }

const (
	wholeChanged       = "every block changed"
	wholeForeign       = "line ends or a leading mark that the store does not write"
	wholeRuleFirst     = "a text that opens with a horizontal rule"
	wholeOpen          = "a fence or a typed block stays open"
	wholeUnsureClosing = "a fence or a typed block that its own indentation does not close"
	wholeFootnote      = "a footnote definition changed"
	wholeNestedNote    = "a footnote definition inside another block"
	wholeLink          = "a link definition"
	wholeRepeatedID    = "a block id stands twice"
)

// Changed answers the parts to read, in order, or a reason why the whole text must be read.
//
// A block owns the empty lines after it, and a part holds whole blocks of the stored text. Between
// two parts both texts hold the same bytes. A reader adds the unchanged block on each side of a
// part. Two equal texts have no parts and no reason. Where the stored text is one block, the whole
// text is its part, so that Rows or a reader of that block can still find less to read.
//
// The parts say nothing of what only the whole document shows: whether an unchanged block reads
// back as it is stored, whether the document stays within its limits, and whether a part reads at
// all. A part that is refused, or beside which an unchanged block reads otherwise than it is stored,
// gives no answer for the text. Nor do the parts say whether an unchanged block is still written as
// it is stored: an empty quote or an empty item anywhere in a text can change how an empty line of
// code in a list far away is written.
func Changed(stored string, blocks []Block, text string) (parts []Part, whole string) {
	if stored == text {
		return nil, ""
	}
	if strings.IndexByte(text, '\r') >= 0 || strings.HasPrefix(text, "\ufeff") {
		return nil, wholeForeign
	}
	if opensWithRule(stored) || opensWithRule(text) {
		return nil, wholeRuleFirst
	}
	f := finder{stored: stored, text: text, blocks: blocks, opening: untilEmptyLine}
	holes := f.grow(f.differing())
	if whole = f.reachingPast(holes); whole != "" {
		return nil, whole
	}
	parts = make([]Part, len(holes))
	for index, h := range holes {
		parts[index] = f.part(h)
	}
	return parts, ""
}

type finder struct {
	stored, text string
	blocks       []Block
	opening      func(text string) string
}

func (f *finder) part(h hole) Part {
	return Part{Stored: Range{f.start(h.from), f.start(h.to)}, New: Range{h.start, h.end}}
}

type hole struct {
	from, to, start, end int
	filled               bool
}

func (f *finder) start(block int) int {
	switch block {
	case 0:
		return 0
	case len(f.blocks):
		return len(f.stored)
	}
	return f.blocks[block].Start
}

func (f *finder) piece(block int) string {
	return f.stored[f.start(block):f.start(block+1)]
}

func (f *finder) differing() []hole {
	count := len(f.blocks)
	if count == 0 {
		return []hole{{end: len(f.text)}}
	}
	front := commonPrefix(f.stored, f.text)
	from := sort.Search(count, func(block int) bool { return f.start(block+1) > front })
	low := f.start(from)
	back := len(f.stored) - commonSuffix(f.stored[low:], f.text[low:])
	to := from + sort.Search(count-from, func(block int) bool { return f.start(from+block) >= back })
	return f.between(hole{from: from, to: to, start: low, end: len(f.text) - len(f.stored) + f.start(to)})
}

func (f *finder) between(h hole) []hole {
	if h.to-h.from < 2 || h.start == h.end {
		return []hole{h}
	}
	var holes []hole
	from, start := h.from, h.start
	for _, found := range f.sameOpenings(h) {
		if found.block < from || found.at < start {
			continue
		}
		last, at := found.block, found.at
		for last < h.to && strings.HasPrefix(f.text[at:h.end], f.piece(last)) {
			at += len(f.piece(last))
			last++
		}
		if last == found.block {
			continue
		}
		first, begin := found.block, found.at
		for first > from && strings.HasSuffix(f.text[start:begin], f.piece(first-1)) {
			first--
			begin -= len(f.piece(first))
		}
		holes = appendHole(holes, hole{from: from, to: first, start: start, end: begin})
		from, start = last, at
	}
	return appendHole(holes, hole{from: from, to: h.to, start: start, end: h.end})
}

func appendHole(holes []hole, h hole) []hole {
	if h.from == h.to && h.start == h.end {
		return holes
	}
	return append(holes, h)
}

type opening struct{ block, at int }

func (f *finder) sameOpenings(h hole) []opening {
	type sighting struct{ stored, found, next int }
	type place struct{ at, next int }
	index := make(map[string]int32, h.to-h.from)
	sightings := make([]sighting, 0, h.to-h.from)
	of := make([]int32, h.to-h.from)
	for block := h.from; block < h.to; block++ {
		lines := f.opening(f.piece(block))
		known, ok := index[lines]
		if !ok {
			known = int32(len(sightings))
			index[lines] = known
			sightings = append(sightings, sighting{next: -1})
		}
		sightings[known].stored++
		of[block-h.from] = known
	}
	places := make([]place, 0, h.to-h.from)
	last := make([]int32, len(sightings))
	for at := h.start; at < h.end; {
		lines := f.opening(f.text[at:h.end])
		if lines == "" {
			at += len(firstLine(f.text[at:h.end]))
			continue
		}
		if known, ok := index[lines]; ok {
			if s := &sightings[known]; s.found < s.stored {
				places = append(places, place{at: at, next: -1})
				if s.found == 0 {
					s.next = len(places) - 1
				} else {
					places[last[known]].next = len(places) - 1
				}
				last[known] = int32(len(places) - 1)
				s.found++
			} else {
				s.found = s.stored + 1
			}
		}
		at += len(lines)
	}
	found := make([]opening, 0, len(places))
	for block := h.from; block < h.to; block++ {
		if s := &sightings[of[block-h.from]]; s.found == s.stored {
			found = append(found, opening{block, places[s.next].at})
			s.next = places[s.next].next
		}
	}
	return longestRising(found)
}

func longestRising(found []opening) []opening {
	if sort.SliceIsSorted(found, func(i, j int) bool { return found[i].at < found[j].at }) {
		return found
	}
	tails := make([]int, 0, len(found))
	before := make([]int, len(found))
	for index := range found {
		length := sort.Search(len(tails), func(length int) bool { return found[tails[length]].at >= found[index].at })
		before[index] = -1
		if length > 0 {
			before[index] = tails[length-1]
		}
		if length == len(tails) {
			tails = append(tails, index)
		} else {
			tails[length] = index
		}
	}
	rising := make([]opening, len(tails))
	for length, index := len(tails)-1, tails[len(tails)-1]; length >= 0; length-- {
		rising[length] = found[index]
		index = before[index]
	}
	return rising
}

func (f *finder) grow(holes []hole) []hole {
	grown := holes[:0]
	for len(holes) > 0 {
		h := holes[0]
		holes = f.growForward(&h, holes[1:])
		grown = f.growBack(&h, grown)
		holes = f.growForward(&h, holes)
		grown = append(grown, h)
	}
	return grown
}

func (f *finder) growForward(h *hole, later []hole) []hole {
	for h.to < len(f.blocks) && f.reachesForward(h) {
		for emptied := true; emptied && h.to < len(f.blocks); {
			emptied = f.emptied(h.to)
			h.end += len(f.piece(h.to))
			h.to++
			if len(later) > 0 && later[0].from == h.to {
				h.to, h.end, emptied = later[0].to, later[0].end, false
				later = later[1:]
			}
		}
	}
	return later
}

func (f *finder) growBack(h *hole, earlier []hole) []hole {
	for h.from > 0 && f.reachesBack(h) {
		for emptied := true; emptied && h.from > 0; {
			h.from--
			emptied = f.emptied(h.from)
			h.start -= len(f.piece(h.from))
			if last := len(earlier) - 1; last >= 0 && earlier[last].to == h.from {
				before := earlier[last]
				earlier = earlier[:last]
				h.from, h.start, h.filled, emptied = before.from, before.start, true, false
				if before.filled {
					return earlier
				}
			}
		}
	}
	return earlier
}

func (f *finder) reachesForward(h *hole) bool {
	if !apart(f.text, h.end) || !apart(f.stored, f.start(h.to)) {
		return true
	}
	next := h.to
	for next < len(f.blocks) && f.emptied(next) {
		next++
	}
	if next == len(f.blocks) {
		return false
	}
	if h.start == 0 && (h.to == 0 || f.isBlank(h)) || indented(f.piece(next)) || opensContainer(trimStart(f.piece(next))) && f.isBesideCode(h) {
		return true
	}
	if !f.isList(next) {
		return false
	}
	if before := f.filledBefore(h.to); before >= 0 && f.blocks[before].Kind == f.blocks[next].Kind {
		return true
	}
	if f.isBlank(h) {
		return f.isList(f.filledBefore(h.from))
	}
	return endsInList(f.text[h.start:h.end])
}

func (f *finder) reachesBack(h *hole) bool {
	if !apart(f.text, h.start) {
		return true
	}
	part := f.text[h.start:h.end]
	for part != "" && blank(firstLine(part)) {
		part = part[len(firstLine(part)):]
	}
	before := f.filledBefore(h.from)
	return indented(part) || itemMarker(part) > 0 && f.isList(before) || opensContainer(part) && f.isIndentedCode(before)
}

func (f *finder) isBlank(h *hole) bool {
	h.filled = h.filled || !blank(f.text[h.start:h.end])
	return !h.filled
}

func opensContainer(text string) bool {
	return strings.HasPrefix(text, ">") || itemMarker(text) > 0
}

func (f *finder) isBesideCode(h *hole) bool {
	if f.isIndentedCode(f.filledBefore(h.to)) || f.isBlank(h) && f.isIndentedCode(f.filledBefore(h.from)) {
		return true
	}
	column, _ := indentation(lastLine(trimEnd(f.text[h.start:h.end])), 0)
	return column >= 4
}

func (f *finder) isIndentedCode(block int) bool {
	return block >= 0 && f.blocks[block].Kind == "code_block" && indented(f.stored[f.blocks[block].Start:])
}

func apart(text string, at int) bool {
	if at == 0 || at == len(text) {
		return true
	}
	if text[at-1] != '\n' {
		return false
	}
	return blank(lastLine(text[:at-1])) || blank(firstLine(text[at:]))
}

func (f *finder) emptied(block int) bool {
	countRead(1)
	return f.blocks[block].Start == f.blocks[block].End
}

func (f *finder) filledBefore(block int) int {
	for block--; block >= 0 && f.emptied(block); block-- {
	}
	return block
}

func (f *finder) isList(block int) bool {
	return block >= 0 && (f.blocks[block].Kind == "bullet_list" || f.blocks[block].Kind == "ordered_list")
}

func commonPrefix(a, b string) int {
	const stride = 256
	same, limit := 0, min(len(a), len(b))
	for same+stride <= limit && a[same:same+stride] == b[same:same+stride] {
		same += stride
	}
	for same < limit && a[same] == b[same] {
		same++
	}
	return same
}

func commonSuffix(a, b string) int {
	const stride = 256
	same, limit := 0, min(len(a), len(b))
	for same+stride <= limit && a[len(a)-same-stride:len(a)-same] == b[len(b)-same-stride:len(b)-same] {
		same += stride
	}
	for same < limit && a[len(a)-same-1] == b[len(b)-same-1] {
		same++
	}
	return same
}
