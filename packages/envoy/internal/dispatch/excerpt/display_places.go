package excerpt

import (
	"cmp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Places is where the display read of a text draws code, where the text's top-level blocks
// stand, each a range of the text's own bytes as it was handed in, and how many matches its tree
// marks. pmdoc's readDisplayPlaces makes it.
type Places struct {
	// Code is the bytes the read draws as code text, in order, with ranges that touch merged: each
	// byte of the text that a code span's text or a code block's text is copied from, and none the
	// read leaves out of it.
	Code []Range
	// Skipped is the bytes the read leaves out between two bytes of one code text it draws, in
	// order, such as the containers' prefixes before its later lines (a block quote's `>` markers, a
	// list item's indentation, an indented code block's own four columns) and a table cell's
	// backslash before `|`.
	Skipped []Range
	// Fences is each fenced code block's opening line, in order: no text of the read, but where a
	// fenced block opens it draws a code block, so that one holding no line still draws code there.
	Fences []Range
	// Blocks is the text's top-level blocks, in order, every byte of the text in one of them but
	// the byte order mark the read drops (text.WithoutLeadingMark), which belongs to no block: the
	// front matter, and each block of the body from where it opens to where the next one opens.
	Blocks []Range
	// Marks is how many matches the tree the reader is shown marks.
	Marks int
}

// drawsCode reports whether the read draws any code: a code text, or a fenced block that may hold
// none.
func (places Places) drawsCode() bool {
	return len(places.Code) > 0 || len(places.Fences) > 0
}

type Range struct{ Start, Stop int }

// MergedRanges is ranges in order, each run of ranges that overlap or touch one range, written in
// place.
func MergedRanges(ranges []Range) []Range {
	slices.SortFunc(ranges, func(a, b Range) int { return cmp.Compare(a.Start, b.Start) })
	merged := ranges[:0]
	for _, each := range ranges {
		if last := len(merged) - 1; last >= 0 && each.Start <= merged[last].Stop {
			merged[last].Stop = max(merged[last].Stop, each.Stop)
			continue
		}
		merged = append(merged, each)
	}
	return merged
}

// Piece says that a text's bytes [from, to) are another text's bytes from at on, byte for
// byte: a part of an answer that is a part of its source, or of a code text the part of the source
// it is copied from. A list of them maps a text into the other, in the text's order, and a byte of
// the text no piece holds, a sentinel of an answer or a column a code text writes as a space,
// stands nowhere in the other.
type Piece struct{ From, To, At int }

// AppendPiece is pieces with text's [from, to) standing at at in the other text, joined to the
// last piece where it carries that one on; an empty range adds nothing.
func AppendPiece(pieces []Piece, from, to, at int) []Piece {
	if from >= to {
		return pieces
	}
	if last := len(pieces) - 1; last >= 0 && pieces[last].To == from && pieces[last].At+pieces[last].To-pieces[last].From == at {
		pieces[last].To = to
		return pieces
	}
	return append(pieces, Piece{From: from, To: to, At: at})
}

// appendUnmarkedPieces is pieces with marked, which stands at from in a text, standing at at in
// the other: every byte of marked but the sentinels start and stop, which stand nowhere there, is
// the other's next byte. A sentinel is read where strings.NewReplacer(start, "", stop, "") takes
// one out, start before stop at the same byte, and an empty one is none.
func appendUnmarkedPieces(pieces []Piece, from int, marked string, at int, start, stop string) []Piece {
	run := 0
	for index := 0; index < len(marked); {
		sentinel := 0
		switch {
		case start != "" && strings.HasPrefix(marked[index:], start):
			sentinel = len(start)
		case stop != "" && strings.HasPrefix(marked[index:], stop):
			sentinel = len(stop)
		}
		if sentinel == 0 {
			index++
			continue
		}
		pieces = AppendPiece(pieces, from+run, from+index, at)
		at += index - run
		index += sentinel
		run = index
	}
	return AppendPiece(pieces, from+run, from+len(marked), at)
}

// composedPieces maps a text through outer into a second text and through inner on into a third:
// the parts of each piece of outer that a piece of inner holds. Both are in order, and outer's
// pieces stand in the second text in order too, as a text the balancer only took bytes out of does.
func composedPieces(outer, inner []Piece) []Piece {
	composed := make([]Piece, 0, len(outer)+len(inner))
	first := 0
	for _, piece := range outer {
		start, stop := piece.At, piece.At+piece.To-piece.From
		for first < len(inner) && inner[first].To <= start {
			first++
		}
		for _, next := range inner[first:] {
			if next.From >= stop {
				break
			}
			from, to := max(start, next.From), min(stop, next.To)
			composed = AppendPiece(composed, piece.From+from-start, piece.From+to-start, next.At+from-next.From)
		}
	}
	return composed
}

// pieceSpelled is markdown, which pieces map into a text it is cut from, spelled as a piece of
// that text (text.PieceMarkdown) where its first byte stands past that text's first: a U+FEFF it starts
// with is content there, which a read of markdown as a whole text would drop as a byte order mark.
// The line feed the spelling puts in front stands at no byte of the other text, so each piece moves
// on past it, written in place. Where the first byte is the other text's first, a U+FEFF it starts
// with is that text's own byte order mark, and markdown comes back as it came, as it does where the
// first byte stands nowhere in the other text, as a sentinel does.
func pieceSpelled(markdown string, pieces []Piece) (string, []Piece) {
	if len(pieces) == 0 || pieces[0].From > 0 || pieces[0].At == 0 {
		return markdown, pieces
	}
	spelled := text.PieceMarkdown(markdown)
	if lead := len(spelled) - len(markdown); lead > 0 {
		for index := range pieces {
			pieces[index].From += lead
			pieces[index].To += lead
		}
	}
	return spelled, pieces
}

// drawsOutside reports whether drawn, the places of an answer that pieces map into the source held
// is the places of, draws code that is not the source's code byte for byte (drawsCodeOutside): its
// code text where held draws no code text, a code text it joins across bytes it leaves out of it
// where held has bytes between them that its read does not leave out of a code text, a byte it
// leaves out of the middle of a code text where held draws one (skipsCode), or a fenced block it
// opens where held draws neither code text nor a fence's opening line. taken is the ranges of the
// source the balancer took out (takenFrom).
func (held Places) drawsOutside(drawn Places, pieces []Piece, taken []Range) bool {
	if drawsCodeOutside(drawn.Code, drawn.Skipped, pieces, held.Code, held.Skipped, taken) ||
		skipsCode(drawn.Skipped, pieces, held.Code) {
		return true
	}
	return len(drawn.Fences) > 0 &&
		drawsCodeOutside(drawn.Fences, nil, pieces, MergedRanges(slices.Concat(held.Code, held.Fences)), nil, taken)
}

// skipsCode reports whether a byte of skipped, the bytes an answer's read leaves out between two
// bytes of one code text it draws, maps by pieces to a byte of held, where the source's read draws
// code text: the code text the answer draws there runs on past a byte that the source's holds,
// as a table cell's code span does past the backslash of `\|` that a fenced block holding the
// table draws. The three lists are in order, and pieces map skipped into the source in order, so
// the walk reads each once.
func skipsCode(skipped []Range, pieces []Piece, held []Range) bool {
	first, holding := 0, 0
	for _, gap := range skipped {
		for first < len(pieces) && pieces[first].To <= gap.Start {
			first++
		}
		for _, piece := range pieces[first:] {
			if piece.From >= gap.Stop {
				break
			}
			from, to := max(gap.Start, piece.From), min(gap.Stop, piece.To)
			if from >= to {
				continue
			}
			start, stop := piece.At+from-piece.From, piece.At+to-piece.From
			for holding < len(held) && held[holding].Stop <= start {
				holding++
			}
			if holding < len(held) && held[holding].Start < stop {
				return true
			}
		}
	}
	return false
}

// drawsCodeOutside reports whether an answer, whose display read draws code at drawn, its own
// ranges in order, and leaves out of a code text the bytes of gaps, each between two ranges of one
// code text, draws code that is not the source's code byte for byte: a byte that pieces map to a
// byte of the source held does not hold, held being where the source's read draws that code; two
// bytes of one range of drawn that map to bytes of the source with others between them, which
// the answer took out of that code; two bytes of one code text on either side of a gap that map
// to bytes of the source with others between them than the bytes of one range of skipped, the
// bytes the source's read leaves out between two bytes of one code text, so that the answer joins
// across the gap what the source draws apart, or takes code out of it there; or a byte that maps
// into a range of held that taken, the ranges of the source the balancer took out (takenFrom),
// holds a byte of, so that the code the answer draws there is shorter than the source's. A byte of
// the answer that no piece maps, a sentinel, stands nowhere in the source and holds nothing to
// check, and the bytes of the source on either side of it stand side by side. Each of the six
// lists is in order, and the bytes pieces map drawn to stand in the source in order too, as an
// answer cut from it and only shortened does, so the walk reads each list once, side by side.
func drawsCodeOutside(drawn, gaps []Range, pieces []Piece, held, skipped, taken []Range) bool {
	// first is the first piece that ends past the code read, gap the first gap that ends at or past
	// its start, holding the first range of held that ends past the byte read, skip the first range
	// of skipped that ends at or past it, and cut the first range of taken that ends past holding's
	// start.
	first, gap, holding, skip, cut := 0, 0, 0, 0, 0
	// next is the byte of the source the code text's next mapped byte must be, -1 before its first;
	// across says a gap stands between the code text's last mapped byte and its next, so the
	// source may hold a range of skipped between theirs.
	next, across := -1, false
	for _, code := range drawn {
		for gap < len(gaps) && gaps[gap].Stop < code.Start {
			gap++
		}
		if gap < len(gaps) && gaps[gap].Stop == code.Start {
			across = true
		} else {
			next, across = -1, false
		}
		for first < len(pieces) && pieces[first].To <= code.Start {
			first++
		}
		for _, piece := range pieces[first:] {
			if piece.From >= code.Stop {
				break
			}
			from, to := max(code.Start, piece.From), min(code.Stop, piece.To)
			if from >= to {
				continue
			}
			start, stop := piece.At+from-piece.From, piece.At+to-piece.From
			if next >= 0 && start != next {
				if !across || start < next {
					return true
				}
				for skip < len(skipped) && skipped[skip].Stop < start {
					skip++
				}
				if skip == len(skipped) || skipped[skip].Start > next {
					return true
				}
			}
			across = false
			for holding < len(held) && held[holding].Stop <= start {
				holding++
			}
			if holding == len(held) || held[holding].Start > start || held[holding].Stop < stop {
				return true
			}
			for cut < len(taken) && taken[cut].Stop <= held[holding].Start {
				cut++
			}
			if cut < len(taken) && taken[cut].Start < held[holding].Stop {
				return true
			}
			next = stop
		}
	}
	return false
}

// opensFenceOn reports whether the read opens a fenced code block on the line [start, stop) of
// the text: whether one of fences, each from its fence on to the end of its line, starts on it.
func (places Places) opensFenceOn(start, stop int) bool {
	at, _ := slices.BinarySearchFunc(places.Fences, start, func(fence Range, start int) int {
		return cmp.Compare(fence.Start, start)
	})
	return at < len(places.Fences) && places.Fences[at].Start < stop
}

// in is places, the places of a text that pieces map into a source, as places of the source: each
// range of code, each range skipped, which drawsCodeOutside reads of a source's places, and each
// fence line as the bytes of the source it holds (sourceRanges), and each block from the byte of
// the source its first byte maps to. A byte no piece maps, a sentinel, is no byte of the source,
// so a range it alone holds is none and a block that opens at it opens at the source's next byte.
// The marks are the text's tree's, which no map moves.
func (places Places) in(pieces []Piece) Places {
	// offset is the byte of the source the text's byte at offset maps to, or the next one it does.
	offset := func(offset int) int {
		at, _ := slices.BinarySearchFunc(pieces, offset, func(piece Piece, offset int) int {
			if piece.To <= offset {
				return -1
			}
			return 1
		})
		if at == len(pieces) {
			if at == 0 {
				return 0
			}
			return pieces[at-1].At + pieces[at-1].To - pieces[at-1].From
		}
		return pieces[at].At + max(offset-pieces[at].From, 0)
	}
	blocks := make([]Range, len(places.Blocks))
	for index, block := range places.Blocks {
		blocks[index] = Range{Start: offset(block.Start), Stop: offset(block.Stop)}
	}
	return Places{
		Code:    sourceRanges(places.Code, pieces),
		Skipped: sourceRanges(places.Skipped, pieces),
		Fences:  sourceRanges(places.Fences, pieces),
		Blocks:  blocks,
		Marks:   places.Marks,
	}
}

// sourceRanges is ranges, ranges of a text in order, as the bytes of a source that pieces map them
// to, in order, with ranges that touch merged; a byte no piece maps holds none.
func sourceRanges(ranges []Range, pieces []Piece) []Range {
	var mapped []Range
	first := 0
	for _, each := range ranges {
		for first < len(pieces) && pieces[first].To <= each.Start {
			first++
		}
		for _, piece := range pieces[first:] {
			if piece.From >= each.Stop {
				break
			}
			if from, to := max(each.Start, piece.From), min(each.Stop, piece.To); from < to {
				mapped = append(mapped, Range{Start: piece.At + from - piece.From, Stop: piece.At + to - piece.From})
			}
		}
	}
	return MergedRanges(mapped)
}

// takenFrom is the ranges of a text of size bytes that kept, the pieces of a text balanced from it
// (balanceCutMarkdown), holds no byte of: what the balancer took out, in order.
func takenFrom(kept []Piece, size int) []Range {
	var taken []Range
	at := 0
	for _, piece := range kept {
		if piece.At > at {
			taken = append(taken, Range{Start: at, Stop: piece.At})
		}
		at = piece.At + piece.To - piece.From
	}
	if at < size {
		taken = append(taken, Range{Start: at, Stop: size})
	}
	return taken
}

// run is the run of top-level blocks of source, the text places were read from, that holds
// [from, to): from the start of the line the block holding the range's first byte opens on
// (snippetLineStart) to the end of the last line, blank lines aside, of the block holding its last
// byte (snippetLineEnd). It always holds the range.
func (places Places) run(source string, from, to int) (int, int) {
	holding := func(offset int) Range {
		at, _ := slices.BinarySearchFunc(places.Blocks, offset, func(each Range, offset int) int {
			if each.Stop <= offset {
				return -1
			}
			return 1
		})
		if at == len(places.Blocks) {
			return Range{Start: 0, Stop: len(source)}
		}
		return places.Blocks[at]
	}
	first, last := holding(from), holding(to-1)
	stop := snippetLineEnd(source, last.Start+len(strings.TrimRight(source[last.Start:last.Stop], " \t\r\n")))
	return min(snippetLineStart(source, first.Start), from), max(stop, to)
}
