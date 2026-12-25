package pmdoc

import (
	"bytes"
	"cmp"
	"slices"
	"strings"

	"github.com/yuin/goldmark/ast"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// ReadBodyReferences reads references without delivering a picker link that the body displays
// inside the alt text of a reference image. It runs the display reader only when the reference
// scan finds such a candidate.
func ReadBodyReferences(markdown string, origins text.Origins) []text.Located {
	return text.ExtractAtWithReferenceImages(markdown, origins, drawnBodyReferenceImages)
}

func drawnBodyReferenceImages(markdown string) map[int]struct{} {
	back, mark := offsetsBack(markdown)
	read := referenceImageRead{back: back, mark: mark}
	readForDisplay(markdown, DisplayBody, &read)
	return read.starts
}

type referenceImageRead struct {
	back   []int
	body   int
	mark   int
	starts map[int]struct{}
}

func (r *referenceImageRead) spans(body int, _ []textRange) {
	r.body = body
}

func (*referenceImageRead) parsed(ast.Node, []byte, int) {}

func (r *referenceImageRead) drawn(root ast.Node, source []byte, offset int) {
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		image, ok := node.(*ast.Image)
		if entering && ok && image.Reference != nil && image.Pos() >= 0 && image.Pos() < len(source) {
			pos := r.body + offset + image.Pos()
			if r.back != nil {
				pos = r.back[pos]
			} else {
				pos += r.mark
			}
			if r.starts == nil {
				r.starts = make(map[int]struct{})
			}
			r.starts[pos] = struct{}{}
		}
		return ast.WalkContinue, nil
	})
}

func (r *referenceImageRead) literal() {
	r.starts = nil
}

type displayPlaces struct {
	code    []textRange
	skipped []textRange
	fences  []textRange
	blocks  []textRange
	marks   int
}

func (places displayPlaces) drawsCode() bool {
	return len(places.code) > 0 || len(places.fences) > 0
}

func readDisplayPlaces(markdown string, mode DisplayMode, start, stop string) displayPlaces {
	var read placesRead
	_, marks := highlightSnippet(displayModeSteps(readForDisplay(markdown, mode, &read), mode), start, stop, false)
	if read.noTree {
		_, begin := text.WithoutLeadingMark(markdown)
		return displayPlaces{blocks: []textRange{{begin, len(markdown)}}, marks: marks}
	}
	back, shift := offsetsBack(markdown)
	return displayPlaces{
		code:    mergedRanges(mappedBack(read.code, back, shift)),
		skipped: mergedRanges(mappedBack(read.skipped, back, shift)),
		fences:  mergedRanges(mappedBack(read.fences, back, shift)),
		blocks:  mappedBack(read.blocks, back, shift),
		marks:   marks,
	}
}

type placesRead struct {
	body                          int
	code, skipped, fences, blocks []textRange
	pieces                        []sourcePiece
	noTree                        bool
}

func (read *placesRead) spans(body int, spans []textRange) {
	read.body = body
	read.blocks = make([]textRange, 0, len(spans)+1)
	if body > 0 {
		read.blocks = append(read.blocks, textRange{0, body})
	}
	for _, span := range spans {
		read.blocks = append(read.blocks, textRange{body + span.start, body + span.stop})
	}
}

func (*placesRead) parsed(ast.Node, []byte, int) {}

func (read *placesRead) drawn(root ast.Node, body []byte, offset int) {
	read.appendDisplayCode(root, body, read.body+offset)
}

func (read *placesRead) literal() {
	read.noTree = true
}

func (read *placesRead) appendDisplayCode(root ast.Node, body []byte, shift int) {
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := node.(type) {
		case *ast.CodeSpan:
			if !insideImage(node) {
				read.appendCodeSpan(node, body, shift)
			}
			return ast.WalkSkipChildren, nil
		case *ast.FencedCodeBlock:
			if start := node.Pos(); start >= 0 && start < len(body) {
				end := len(body)
				if feed := bytes.IndexByte(body[start:], '\n'); feed >= 0 {
					end = start + feed
				}
				read.fences = append(read.fences, textRange{shift + start, shift + end})
			}
			fencedCodeTextPieces(node, body, &read.pieces)
			read.appendCode(read.pieces, shift)
			return ast.WalkSkipChildren, nil
		case *ast.CodeBlock:
			codeBlockTextPieces(node.Lines(), body, &read.pieces)
			read.appendCode(read.pieces, shift)
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
}

func (read *placesRead) appendCodeSpan(span *ast.CodeSpan, body []byte, shift int) {
	if _, multiline := multilineCodeSpanTextPieces(span, body, &read.pieces); multiline {
		read.appendCode(read.pieces, shift)
		return
	}
	if text, _ := span.FirstChild().(*ast.Text); text != nil && text == span.LastChild() && text.Segment.Start < text.Segment.Stop {
		read.code = append(read.code, textRange{shift + text.Segment.Start, shift + text.Segment.Stop})
	}
}

func (read *placesRead) appendCode(pieces []sourcePiece, shift int) {
	opened := len(read.code)
	for _, piece := range pieces {
		read.code = append(read.code, textRange{shift + piece.at, shift + piece.at + piece.to - piece.from})
	}
	read.skip(opened)
}

func (read *placesRead) skip(opened int) {
	for index := opened + 1; index < len(read.code); index++ {
		if previous := read.code[index-1]; previous.stop < read.code[index].start {
			read.skipped = append(read.skipped, textRange{previous.stop, read.code[index].start})
		}
	}
}

func offsetsBack(markdown string) (back []int, mark int) {
	unmarked, mark := text.WithoutLeadingMark(markdown)
	if !strings.Contains(unmarked, "\r\n") && strings.IndexByte(unmarked, 0) < 0 {
		return nil, mark
	}
	back = make([]int, 0, len(unmarked)+2*strings.Count(unmarked, "\x00")+1)
	for at := 0; at < len(unmarked); at++ {
		switch {
		case unmarked[at] == '\r' && at+1 < len(unmarked) && unmarked[at+1] == '\n':
			back = append(back, mark+at)
			at++
		case unmarked[at] == 0:
			back = append(back, mark+at, mark+at, mark+at)
		default:
			back = append(back, mark+at)
		}
	}
	return append(back, len(markdown)), mark
}

func mappedBack(ranges []textRange, back []int, mark int) []textRange {
	switch {
	case back != nil:
		for index, each := range ranges {
			ranges[index] = textRange{back[each.start], back[each.stop]}
		}
	case mark > 0:
		for index := range ranges {
			ranges[index].start += mark
			ranges[index].stop += mark
		}
	}
	return ranges
}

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

type sourcePiece struct{ from, to, at int }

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

func piecesWithin(pieces []sourcePiece, from, to int) []sourcePiece {
	within := pieces[:0]
	for _, piece := range pieces {
		if start, stop := max(piece.from, from), min(piece.to, to); start < stop {
			within = append(within, sourcePiece{start - from, stop - from, piece.at + start - piece.from})
		}
	}
	return within
}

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

func pieceSpelled(markdown string, pieces []sourcePiece) (string, []sourcePiece) {
	if len(pieces) == 0 || pieces[0].from > 0 || pieces[0].at == 0 {
		return markdown, pieces
	}
	spelled := PieceMarkdown(markdown)
	if lead := len(spelled) - len(markdown); lead > 0 {
		for index := range pieces {
			pieces[index].from += lead
			pieces[index].to += lead
		}
	}
	return spelled, pieces
}

func (held displayPlaces) drawsOutside(drawn displayPlaces, pieces []sourcePiece, taken []textRange) bool {
	if drawsCodeOutside(drawn.code, drawn.skipped, pieces, held.code, held.skipped, taken) ||
		skipsCode(drawn.skipped, pieces, held.code) {
		return true
	}
	return len(drawn.fences) > 0 &&
		drawsCodeOutside(drawn.fences, nil, pieces, mergedRanges(slices.Concat(held.code, held.fences)), nil, taken)
}

func skipsCode(skipped []textRange, pieces []sourcePiece, held []textRange) bool {
	first, holding := 0, 0
	for _, gap := range skipped {
		for first < len(pieces) && pieces[first].to <= gap.start {
			first++
		}
		for _, piece := range pieces[first:] {
			if piece.from >= gap.stop {
				break
			}
			from, to := max(gap.start, piece.from), min(gap.stop, piece.to)
			if from >= to {
				continue
			}
			start, stop := piece.at+from-piece.from, piece.at+to-piece.from
			for holding < len(held) && held[holding].stop <= start {
				holding++
			}
			if holding < len(held) && held[holding].start < stop {
				return true
			}
		}
	}
	return false
}

func drawsCodeOutside(drawn, gaps []textRange, pieces []sourcePiece, held, skipped, taken []textRange) bool {
	first, gap, holding, skip, cut := 0, 0, 0, 0, 0
	next, across := -1, false
	for _, code := range drawn {
		for gap < len(gaps) && gaps[gap].stop < code.start {
			gap++
		}
		if gap < len(gaps) && gaps[gap].stop == code.start {
			across = true
		} else {
			next, across = -1, false
		}
		for first < len(pieces) && pieces[first].to <= code.start {
			first++
		}
		for _, piece := range pieces[first:] {
			if piece.from >= code.stop {
				break
			}
			from, to := max(code.start, piece.from), min(code.stop, piece.to)
			if from >= to {
				continue
			}
			start, stop := piece.at+from-piece.from, piece.at+to-piece.from
			if next >= 0 && start != next {
				if !across || start < next {
					return true
				}
				for skip < len(skipped) && skipped[skip].stop < start {
					skip++
				}
				if skip == len(skipped) || skipped[skip].start > next {
					return true
				}
			}
			across = false
			for holding < len(held) && held[holding].stop <= start {
				holding++
			}
			if holding == len(held) || held[holding].start > start || held[holding].stop < stop {
				return true
			}
			for cut < len(taken) && taken[cut].stop <= held[holding].start {
				cut++
			}
			if cut < len(taken) && taken[cut].start < held[holding].stop {
				return true
			}
			next = stop
		}
	}
	return false
}

func (places displayPlaces) opensFenceOn(start, stop int) bool {
	at, _ := slices.BinarySearchFunc(places.fences, start, func(fence textRange, start int) int {
		return cmp.Compare(fence.start, start)
	})
	return at < len(places.fences) && places.fences[at].start < stop
}

func (places displayPlaces) in(pieces []sourcePiece) displayPlaces {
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
	return displayPlaces{
		code:    sourceRanges(places.code, pieces),
		skipped: sourceRanges(places.skipped, pieces),
		fences:  sourceRanges(places.fences, pieces),
		blocks:  blocks,
		marks:   places.marks,
	}
}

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
	stop := snippetLineEnd(source, last.start+len(strings.TrimRight(source[last.start:last.stop], " \t\r\n")))
	return min(snippetLineStart(source, first.start), from), max(stop, to)
}
