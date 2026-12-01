package pmdoc

import (
	"bytes"
	"cmp"
	"log/slog"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/yuin/goldmark/ast"
)

// textRange is the bytes [start, stop) of a text.
type textRange struct{ start, stop int }

// displayPlaces is where the display read of a text draws code, and where the text's top-level
// blocks stand, each a range of the text's own bytes as it was handed in (readDisplayPlaces).
type displayPlaces struct {
	// code is every range the read draws as code, in order, with ranges that touch merged: the
	// text of each code span, and the lines of each code block together with a fenced block's
	// opening line, so that a fenced block that holds no line still draws code where it opens.
	code []textRange
	// blocks is the text's top-level blocks, in order, every byte of the text in one of them:
	// the front matter, and each block of the body from where it opens to where the next one
	// opens (displaySpans).
	blocks []textRange
}

// readDisplayPlaces is the places of markdown's display read, read as ReadForDisplay reads it,
// with the display reader's own parse: the line endings and every U+0000 written as that read
// writes them (LineFeeds, nulAsReplacement), the front matter apart, and the body read by
// displayRoot and drawn by displayChildren as one document, or one top-level block at a time where
// displayChildren refuses it as one, each block that still refuses being literal text
// (displayBlockByBlock). A read that leaves no tree, markdown displayRoot refuses as a whole or a
// panic, is literal text too: it draws no code and is one block. Each offset of the read is mapped
// back to the byte of markdown it stands for (offsetsBack).
func readDisplayPlaces(markdown string) (places displayPlaces) {
	literal := displayPlaces{blocks: []textRange{{0, len(markdown)}}}
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("pmdoc: the display read of a text's places panicked", "panic", recovered, "stack", string(debug.Stack()))
			places = literal
		}
	}()
	normalized := nulAsReplacement(LineFeeds(markdown))
	source := []byte(normalized)
	_, rest, unclosedFrontmatter := parseFrontmatterBlock(source)
	body := source[rest:]
	root, context, err := displayRoot(body, unclosedFrontmatter, NewWriteBudget())
	if err != nil {
		return literal
	}
	spans := displaySpans(body, root)
	var code []textRange
	if _, err := displayChildren(body, root, context); err == nil {
		code = appendDisplayCode(code, root, body, rest)
	} else {
		budget := NewWriteBudget()
		for _, span := range spans {
			part := body[span.start:span.stop]
			if root, context, err := displayRoot(part, false, budget); err == nil {
				if _, err := displayChildren(part, root, context); err == nil {
					code = appendDisplayCode(code, root, part, rest+span.start)
				}
			}
		}
	}
	blocks := make([]textRange, 0, len(spans)+1)
	if rest > 0 {
		blocks = append(blocks, textRange{0, rest})
	}
	for _, span := range spans {
		blocks = append(blocks, textRange{rest + span.start, rest + span.stop})
	}
	back := offsetsBack(markdown, normalized)
	return displayPlaces{code: mergedRanges(mappedBack(code, back)), blocks: mappedBack(blocks, back)}
}

// appendDisplayCode is code with where root, body's tree as displayChildren drew it, draws code,
// each range moved by shift: the text of each code span but one in an image's alt text, which the
// read draws as words, and each code block's lines, a fenced block's opening line among them. A
// code span's text runs from its first text's first byte to its last text's last, and takes in the
// space goldmark took off each end, as multilineCodeSpanText puts it back.
func appendDisplayCode(code []textRange, root ast.Node, body []byte, shift int) []textRange {
	lines := func(block ast.Node) {
		segments := block.Lines()
		for index := range segments.Len() {
			if segment := segments.At(index); segment.Start < segment.Stop {
				code = append(code, textRange{shift + segment.Start, shift + segment.Stop})
			}
		}
	}
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := node.(type) {
		case *ast.CodeSpan:
			first, _ := node.FirstChild().(*ast.Text)
			last, _ := node.LastChild().(*ast.Text)
			if first != nil && last != nil && !insideImage(node) {
				start, stop := first.Segment.Start, last.Segment.Stop
				if start > 0 && body[start-1] != '`' && stop < len(body) {
					start, stop = start-1, stop+1
				}
				if start < stop {
					code = append(code, textRange{shift + start, shift + stop})
				}
			}
			return ast.WalkSkipChildren, nil
		case *ast.FencedCodeBlock:
			if start := node.Pos(); start >= 0 && start < len(body) {
				end := len(body)
				if feed := bytes.IndexByte(body[start:], '\n'); feed >= 0 {
					end = start + feed
				}
				code = append(code, textRange{shift + start, shift + end})
			}
			lines(node)
			return ast.WalkSkipChildren, nil
		case *ast.CodeBlock:
			lines(node)
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	return code
}

// offsetsBack is, for normalized, markdown as ReadForDisplay writes it (LineFeeds, then
// nulAsReplacement), the byte of markdown each byte of normalized stands for, and the end of
// markdown after them; nil where every byte stands at its own offset. The line feed a CR LF is
// written as stands for the carriage return, so a range that holds it holds both bytes, and each
// of the three bytes of the U+FFFD a U+0000 is written as stands for the U+0000.
func offsetsBack(markdown, normalized string) []int {
	if !strings.Contains(markdown, "\r\n") && strings.IndexByte(markdown, 0) < 0 {
		return nil
	}
	back := make([]int, 0, len(normalized)+1)
	for at := 0; at < len(markdown); at++ {
		switch {
		case markdown[at] == '\r' && at+1 < len(markdown) && markdown[at+1] == '\n':
			back = append(back, at)
			at++
		case markdown[at] == 0:
			back = append(back, at, at, at)
		default:
			back = append(back, at)
		}
	}
	return append(back, len(markdown))
}

// mappedBack is ranges, ranges of a normalized text, in place as ranges of the text it was
// written from (offsetsBack), or ranges as they stand where back is nil.
func mappedBack(ranges []textRange, back []int) []textRange {
	if back == nil {
		return ranges
	}
	for index, each := range ranges {
		ranges[index] = textRange{back[each.start], back[each.stop]}
	}
	return ranges
}

// mergedRanges is ranges in order, each run of ranges that overlap or touch one range, written in
// place.
func mergedRanges(ranges []textRange) []textRange {
	slices.SortFunc(ranges, func(a, b textRange) int { return cmp.Compare(a.start, b.start) })
	merged := ranges[:0]
	for _, each := range ranges {
		if last := len(merged) - 1; last >= 0 && each.start <= merged[last].stop {
			merged[last].stop = max(merged[last].stop, each.stop)
			continue
		}
		merged = append(merged, each)
	}
	return merged
}

// sourcePiece says that a text's bytes [from, to) are another text's bytes from at on, byte for
// byte: a part of an answer that is a part of its source. A list of them maps an answer into its
// source, in the answer's order, and a byte of the answer no piece holds, a sentinel, stands
// nowhere in the source.
type sourcePiece struct{ from, to, at int }

// appendPiece is pieces with text's [from, to) standing at at in the other text, joined to the
// last piece where it carries that one on; an empty range adds nothing.
func appendPiece(pieces []sourcePiece, from, to, at int) []sourcePiece {
	if from >= to {
		return pieces
	}
	if last := len(pieces) - 1; last >= 0 && pieces[last].to == from && pieces[last].at+pieces[last].to-pieces[last].from == at {
		pieces[last].to = to
		return pieces
	}
	return append(pieces, sourcePiece{from, to, at})
}

// appendUnmarkedPieces is pieces with marked, which stands at from in a text, standing at at in
// the other: every byte of marked but the sentinels start and stop, which stand nowhere there, is
// the other's next byte. A sentinel is read where strings.NewReplacer(start, "", stop, "") takes
// one out, start before stop at the same byte, and an empty one is none.
func appendUnmarkedPieces(pieces []sourcePiece, from int, marked string, at int, start, stop string) []sourcePiece {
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
		pieces = appendPiece(pieces, from+run, from+index, at)
		at += index - run
		index += sentinel
		run = index
	}
	return appendPiece(pieces, from+run, from+len(marked), at)
}

// composedPieces maps a text through outer into a second text and through inner on into a third:
// the parts of each piece of outer that a piece of inner holds. Both are in order, and outer's
// pieces stand in the second text in order too, as a text the balancer only took bytes out of does.
func composedPieces(outer, inner []sourcePiece) []sourcePiece {
	composed := make([]sourcePiece, 0, len(outer)+len(inner))
	first := 0
	for _, piece := range outer {
		start, stop := piece.at, piece.at+piece.to-piece.from
		for first < len(inner) && inner[first].to <= start {
			first++
		}
		for _, next := range inner[first:] {
			if next.from >= stop {
				break
			}
			from, to := max(start, next.from), min(stop, next.to)
			composed = appendPiece(composed, piece.from+from-start, piece.from+to-start, next.at+from-next.from)
		}
	}
	return composed
}

// drawsCodeOutside reports whether an answer, whose display read draws code at drawn, its own
// ranges in order, draws code that is not the source's code byte for byte: a byte that pieces map
// to a byte of the source held does not hold, held being where the source's read draws code
// (displayPlaces.code); two bytes of one range of drawn that map to bytes of the source with
// others between them, which the answer took out of that code; or a byte that maps into a range of
// held that taken, the ranges of the source the balancer took out (takenFrom), holds a byte of, so
// that the code the answer draws there is shorter than the source's. A byte of the answer that no
// piece maps, a sentinel, stands nowhere in the source and holds nothing to check, and the bytes of
// the source on either side of it stand side by side.
func drawsCodeOutside(drawn []textRange, pieces []sourcePiece, held, taken []textRange) bool {
	first := 0
	for _, code := range drawn {
		for first < len(pieces) && pieces[first].to <= code.start {
			first++
		}
		// next is the byte of the source the code's next mapped byte must be, -1 before its first.
		next := -1
		for _, piece := range pieces[first:] {
			if piece.from >= code.stop {
				break
			}
			from, to := max(code.start, piece.from), min(code.stop, piece.to)
			if from >= to {
				continue
			}
			start := piece.at + from - piece.from
			if next >= 0 && start != next {
				return true
			}
			holding := rangeHolding(held, start, start+to-from)
			if holding < 0 || overlaps(taken, held[holding:holding+1]) {
				return true
			}
			next = start + to - from
		}
	}
	return false
}

// in is places, the places of a text that pieces map into a source, as places of the source: each
// range of code as the bytes of the source it holds (sourceRanges), and each block from the byte of
// the source its first byte maps to. A byte no piece maps, a sentinel, is no byte of the source,
// so a range of code it alone holds is none and a block that opens at it opens at the source's
// next byte.
func (places displayPlaces) in(pieces []sourcePiece) displayPlaces {
	code := sourceRanges(places.code, pieces)
	// offset is the byte of the source the text's byte at offset maps to, or the next one it does.
	offset := func(offset int) int {
		at, _ := slices.BinarySearchFunc(pieces, offset, func(piece sourcePiece, offset int) int {
			if piece.to <= offset {
				return -1
			}
			return 1
		})
		if at == len(pieces) {
			if at == 0 {
				return 0
			}
			return pieces[at-1].at + pieces[at-1].to - pieces[at-1].from
		}
		return pieces[at].at + max(offset-pieces[at].from, 0)
	}
	blocks := make([]textRange, len(places.blocks))
	for index, block := range places.blocks {
		blocks[index] = textRange{offset(block.start), offset(block.stop)}
	}
	return displayPlaces{code: code, blocks: blocks}
}

// sourceRanges is ranges, ranges of a text in order, as the bytes of a source that pieces map them
// to, in order, with ranges that touch merged; a byte no piece maps holds none.
func sourceRanges(ranges []textRange, pieces []sourcePiece) []textRange {
	var mapped []textRange
	first := 0
	for _, each := range ranges {
		for first < len(pieces) && pieces[first].to <= each.start {
			first++
		}
		for _, piece := range pieces[first:] {
			if piece.from >= each.stop {
				break
			}
			if from, to := max(each.start, piece.from), min(each.stop, piece.to); from < to {
				mapped = append(mapped, textRange{piece.at + from - piece.from, piece.at + to - piece.from})
			}
		}
	}
	return mergedRanges(mapped)
}

// takenFrom is the ranges of a text of size bytes that kept, the pieces of a text balanced from it
// (BalanceCutMarkdown), holds no byte of: what the balancer took out, in order.
func takenFrom(kept []sourcePiece, size int) []textRange {
	var taken []textRange
	at := 0
	for _, piece := range kept {
		if piece.at > at {
			taken = append(taken, textRange{at, piece.at})
		}
		at = piece.at + piece.to - piece.from
	}
	if at < size {
		taken = append(taken, textRange{at, size})
	}
	return taken
}

// overlaps reports whether a range of ranges overlaps a range of held; both are in order, and no
// range of held touches the next.
func overlaps(ranges, held []textRange) bool {
	for _, each := range ranges {
		at, _ := slices.BinarySearchFunc(held, each.start, func(other textRange, offset int) int {
			if other.stop <= offset {
				return -1
			}
			return 1
		})
		if at < len(held) && held[at].start < each.stop {
			return true
		}
	}
	return false
}

// rangeHolding is the index of the range of ranges, which are in order and none touching the next,
// that holds all of [start, stop), or -1 where none does.
func rangeHolding(ranges []textRange, start, stop int) int {
	at, _ := slices.BinarySearchFunc(ranges, start, func(each textRange, offset int) int {
		if each.stop <= offset {
			return -1
		}
		return 1
	})
	if at < len(ranges) && ranges[at].start <= start && stop <= ranges[at].stop {
		return at
	}
	return -1
}

// run is the run of top-level blocks of source, the text places were read from, that holds
// [from, to): from the line the block holding the range's first byte opens on to the end of the
// last line, blank lines aside, of the block holding its last byte. It always holds the range.
func (places displayPlaces) run(source string, from, to int) (int, int) {
	holding := func(offset int) textRange {
		at, _ := slices.BinarySearchFunc(places.blocks, offset, func(each textRange, offset int) int {
			if each.stop <= offset {
				return -1
			}
			return 1
		})
		if at == len(places.blocks) {
			return textRange{0, len(source)}
		}
		return places.blocks[at]
	}
	first, last := holding(from), holding(to-1)
	start := strings.LastIndexByte(source[:first.start], '\n') + 1
	stop := last.start + len(strings.TrimRight(source[last.start:last.stop], " \t\r\n"))
	if feed := strings.IndexByte(source[stop:], '\n'); feed >= 0 {
		stop += feed
	} else {
		stop = len(source)
	}
	return min(start, from), max(stop, to)
}
