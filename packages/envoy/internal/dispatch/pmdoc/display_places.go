package pmdoc

import (
	"bytes"
	"slices"
	"strings"

	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func ReadBodyReferences(markdown string, origins text.Origins) []text.Located {
	return text.ExtractAtWithReferenceImages(markdown, origins, drawnBodyReferenceImages)
}

// ReadBodyPartyReferences infers recipients only from prose whose source the Markdown read owns.
// A parse refusal supplies no body recipients. Explicit targets are handled by the caller.
func ReadBodyPartyReferences(markdown string, origins text.Origins) []text.Located {
	references := ReadBodyReferences(markdown, origins)
	if !slices.ContainsFunc(references, func(ref text.Located) bool {
		return ref.IsParty() && !ref.InCode
	}) {
		return nil
	}
	ranges := bodyPartyRanges(markdown)
	return slices.DeleteFunc(references, func(ref text.Located) bool {
		if ref.InCode || !ref.IsParty() {
			return true
		}
		_, found := slices.BinarySearchFunc(ranges, ref.Offset, func(r textRange, offset int) int {
			if offset >= r.Stop {
				return -1
			}
			if offset < r.Start {
				return 1
			}
			return 0
		})
		return !found
	})
}

func bodyPartyRanges(markdown string) []textRange {
	unmarked, _ := text.WithoutLeadingMark(markdown)
	body := []byte(nulAsReplacement(LineFeeds(unmarked)))
	root, _, err := displayRoot(body, false, NewWriteBudget(), displayDefinitions{})
	if err != nil {
		return nil
	}
	var ranges []textRange
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node.Kind() {
		case ast.KindBlockquote, extensionast.KindFootnote, extensionast.KindFootnoteList:
			return ast.WalkSkipChildren, nil
		case ast.KindParagraph, ast.KindHeading, ast.KindTextBlock, extensionast.KindTableCell:
			for i := range node.Lines().Len() {
				line := node.Lines().At(i)
				ranges = append(ranges, textRange{Start: line.Start, Stop: line.Stop})
			}
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	back, mark := offsetsBack(markdown)
	return mergedRanges(mappedBack(ranges, back, mark))
}

func drawnBodyReferenceImages(markdown string) map[int]struct{} {
	back, mark := offsetsBack(markdown)
	read := referenceImageRead{back: back, mark: mark}
	readForDisplay(markdown, DisplayBody, &read)
	return read.starts
}

type referenceImageRead struct {
	unvisitedDisplay
	back   []int
	body   int
	mark   int
	starts map[int]struct{}
}

func (r *referenceImageRead) spans(body int, _ []textRange) {
	r.body = body
}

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

// readDisplayPlaces is the places of markdown's display read in mode, read by ReadForDisplay's own
// driver (readForDisplay), which hands placesRead each tree it draws, and the matches the tree
// ReadForDisplay answers marks, start and stop being the sentinels each match opens and closes
// with: the drawn tree is finished with the mode's steps (displayModeSteps) and its matches are
// counted by the walk that marks them for DisplaySnippetJSON (highlightSnippet), which rewrites
// this tree, read for nothing else. A read that leaves no tree, markdown displayRoot refuses as a
// whole or a panic, is literal text: it draws no code and is one block, past the byte order mark
// the read drops, and its marks are the literal text's. Each offset of the read is mapped back to
// the byte of markdown it stands for (offsetsBack).
func readDisplayPlaces(markdown string, mode DisplayMode, start, stop string) displayPlaces {
	var read placesRead
	_, marks := highlightSnippet(displayModeSteps(readForDisplay(markdown, mode, &read), mode), start, stop, false)
	if read.noTree {
		_, begin := text.WithoutLeadingMark(markdown)
		return displayPlaces{Blocks: []textRange{{Start: begin, Stop: len(markdown)}}, Marks: marks}
	}
	back, shift := offsetsBack(markdown)
	return displayPlaces{
		Code:    mergedRanges(mappedBack(read.code, back, shift)),
		Skipped: mergedRanges(mappedBack(read.skipped, back, shift)),
		Fences:  mergedRanges(mappedBack(read.fences, back, shift)),
		Blocks:  mappedBack(read.blocks, back, shift),
		Marks:   marks,
	}
}

// placesRead is readDisplayPlaces's visitor of the display read (displayVisitor): the places of the
// text the read reads, at its offsets.
type placesRead struct {
	// body is where the body starts, past the front matter.
	body                          int
	code, skipped, fences, blocks []textRange
	// pieces is the pieces of the code text read last (sourcePiece), its array reused for the next.
	pieces []sourcePiece
	// noTree says the read left no tree, and the places are none.
	noTree bool
}

func (read *placesRead) spans(body int, spans []textRange) {
	read.body = body
	read.blocks = make([]textRange, 0, len(spans)+1)
	if body > 0 {
		read.blocks = append(read.blocks, textRange{Start: 0, Stop: body})
	}
	for _, span := range spans {
		read.blocks = append(read.blocks, textRange{Start: body + span.Start, Stop: body + span.Stop})
	}
}

// parsed leaves the tree as it is: the places are of the tree the read draws.
func (*placesRead) parsed(ast.Node, []byte, int) {}

func (read *placesRead) drawn(root ast.Node, body []byte, offset int) {
	read.appendDisplayCode(root, body, read.body+offset)
}

func (read *placesRead) literal() {
	read.noTree = true
}

// appendDisplayCode adds where root, body's tree as displayChildren drew it, draws code, each range
// moved by shift: to code, the bytes the text of each code span is copied from (appendCodeSpan),
// but not of a span in an image's alt text, which the read draws as words, and the bytes the text
// of each code block is copied from (fencedCodeTextPieces, codeBlockTextPieces); to skipped, the
// bytes the read leaves out between them (appendCode); and to fences, each fenced block's opening
// line, its info string among it, which the read draws as no text.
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
				read.fences = append(read.fences, textRange{Start: shift + start, Stop: shift + end})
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

// appendCodeSpan adds to code the bytes of body span's text is copied from, each range moved by
// shift: a span on one line is its one text, which goldmark took a space off each end of where both
// held one; a span over lines, or one a table cell's escaped pipes split, is the pieces of the text
// multilineCodeSpanText writes (multilineCodeSpanTextPieces).
func (read *placesRead) appendCodeSpan(span *ast.CodeSpan, body []byte, shift int) {
	if _, multiline := multilineCodeSpanTextPieces(span, body, &read.pieces); multiline {
		read.appendCode(read.pieces, shift)
		return
	}
	if text, _ := span.FirstChild().(*ast.Text); text != nil && text == span.LastChild() && text.Segment.Start < text.Segment.Stop {
		read.code = append(read.code, textRange{Start: shift + text.Segment.Start, Stop: shift + text.Segment.Stop})
	}
}

// appendCode adds to code the bytes of the source that pieces, the pieces of a code text, copy,
// each range moved by shift, and to skipped the bytes between them (skip).
func (read *placesRead) appendCode(pieces []sourcePiece, shift int) {
	opened := len(read.code)
	for _, piece := range pieces {
		read.code = append(read.code, textRange{Start: shift + piece.At, Stop: shift + piece.At + piece.To - piece.From})
	}
	read.skip(opened)
}

// skip adds to skipped the bytes between each two ranges of code from opened on, the ranges of
// one code text.
func (read *placesRead) skip(opened int) {
	for index := opened + 1; index < len(read.code); index++ {
		if previous := read.code[index-1]; previous.Stop < read.code[index].Start {
			read.skipped = append(read.skipped, textRange{Start: previous.Stop, Stop: read.code[index].Start})
		}
	}
}

// offsetsBack is, for markdown as ReadForDisplay writes it (text.WithoutLeadingMark, LineFeeds,
// then nulAsReplacement), where the written text stands in markdown: mark, the bytes of the byte
// order mark the read drops, 3 or 0, and back, the byte of markdown each byte of the written text
// stands for and the end of markdown after them. The written text holds no mark, so each of its
// bytes stands mark bytes later in markdown. The line feed a CR LF is written as stands for the
// carriage return, so a range that holds it holds both bytes, and each of the three bytes of the
// U+FFFD a U+0000 is written as stands for the U+0000. A lone carriage return is written as one
// line feed, which stands at its own offset. back is nil where markdown holds no CR LF and no
// U+0000: mark alone then moves every byte (mappedBack), so a text that starts with the mark and
// holds neither builds no table.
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

// mappedBack is ranges, ranges of a normalized text, in place as ranges of the text it was
// written from (offsetsBack): each mapped through back where there is one, and else each moved
// mark bytes on, past the byte order mark the text was written without, which moves none where
// mark is 0.
func mappedBack(ranges []textRange, back []int, mark int) []textRange {
	switch {
	case back != nil:
		for index, each := range ranges {
			ranges[index] = textRange{Start: back[each.Start], Stop: back[each.Stop]}
		}
	case mark > 0:
		for index := range ranges {
			ranges[index].Start += mark
			ranges[index].Stop += mark
		}
	}
	return ranges
}

// piecesWithin is pieces, the pieces of a text in order, as the pieces of its bytes [from, to),
// their offsets counted from from: each cut to that range, written in place.
func piecesWithin(pieces []sourcePiece, from, to int) []sourcePiece {
	within := pieces[:0]
	for _, piece := range pieces {
		if start, stop := max(piece.From, from), min(piece.To, to); start < stop {
			within = append(within, sourcePiece{From: start - from, To: stop - from, At: piece.At + start - piece.From})
		}
	}
	return within
}
