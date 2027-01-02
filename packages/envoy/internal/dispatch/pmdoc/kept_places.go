package pmdoc

import (
	"slices"
	"sort"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// KeepPlaces returns after, which an edit made of before, with the marks of comments, suggestions and asks on the words that
// the edit wrote again. An edit writes the new text of a replacement without the marks of the old one, also where the two
// hold the same words.
//
// A mark that no longer covers all its text goes back on it where that text, in each textblock that held some, stood exactly
// once there, and stands exactly once in the block of that id and the blocks that the edit made, taken together, in the same
// order. A text that is a part of longer words does not count, unless it was one before. Every other mark stays as the edit
// left it, so no mark goes to other text.
//
// It reads the top-level blocks that are not the same node in both documents, and after shares all others with its answer.
func KeepPlaces(before, after *Node) *Node {
	return keepPlaces(before, after, false)
}

// KeepLostPlaces is KeepPlaces for an edit of several operations, where one takes the words out and a later one writes them
// again. It puts back only a mark that the changed blocks no longer hold anywhere, and only in the block that held it.
func KeepLostPlaces(before, after *Node) *Node {
	return keepPlaces(before, after, true)
}

func keepPlaces(before, after *Node, lostAlone bool) *Node {
	first, end := ChangedBlocks(before.Children, after.Children)
	old, next := before.Children[first:len(before.Children)-len(after.Children)+end], after.Children[first:end]
	gone, made := blocksWithout(old, next), blocksWithout(next, old)
	left := map[MarkRef]bool{}
	if lostAlone {
		for _, mark := range ListMarks(made) {
			left[mark.MarkRef] = true
		}
	}
	var rows []PlaceRow
	for _, mark := range ListMarks(gone) {
		if anchorMarkTypes[mark.Type] && !left[mark.MarkRef] {
			rows = append(rows, PlaceRow{Mark: mark.MarkRef})
		}
	}
	if len(rows) == 0 || len(made.Children) == 0 {
		return after
	}
	was, now := newEditedText(gone, rows), newEditedText(made, rows)
	for id, blocks := range now.blocks {
		if _, held := was.blocks[id]; !held {
			now.written = append(now.written, blocks...)
		}
	}
	var placed []placedMark
	for _, row := range rows {
		ranges, lost := was.standIn(now, row.Mark, lostAlone)
		if lost && len(ranges) > 0 {
			attrs, _ := was.places.Marked(row.Mark)
			placed = append(placed, placedMark{Mark: Mark{Type: row.Mark.Type, Attrs: attrs}, ref: row.Mark, ranges: ranges})
		}
	}
	if len(placed) == 0 {
		return after
	}
	marked := make(map[*Node]*Node, len(made.Children))
	for index, block := range withMarksAt(made, placed).Children {
		marked[made.Children[index]] = block
	}
	out := *after
	out.Children = slices.Clone(after.Children)
	for index := first; index < end; index++ {
		if block := marked[out.Children[index]]; block != nil {
			out.Children[index] = block
		}
	}
	return &out
}

func blocksWithout(blocks, others []*Node) *Node {
	held := make(map[*Node]struct{}, len(others))
	for _, other := range others {
		held[other] = struct{}{}
	}
	return &Node{Type: "doc", Children: slices.DeleteFunc(slices.Clone(blocks), func(block *Node) bool {
		_, holds := held[block]
		return holds
	})}
}

type editedText struct {
	text    *QuoteFinder
	places  *PlaceFinder
	order   []BlockSpan
	blocks  map[string][]BlockSpan
	written []BlockSpan
}

func newEditedText(doc *Node, rows []PlaceRow) editedText {
	finder := &QuoteFinder{doc: doc, valid: true}
	finder.whole()
	edited := editedText{text: finder, places: NewPlaceFinder(finder, rows), blocks: map[string][]BlockSpan{}}
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if isTextblock(node.Type) {
			span := BlockSpan{Node: node, Content: Range{From: pos + 1, To: end - 1}}
			edited.order = append(edited.order, span)
			edited.blocks[node.ID()] = append(edited.blocks[node.ID()], span)
		}
		return true
	})
	return edited
}

func (was editedText) standIn(now editedText, mark MarkRef, sameBlock bool) (ranges []Range, lost bool) {
	pieces, err := was.places.Pieces(mark)
	if err != nil {
		return nil, false
	}
	var marked []Range
	for _, part := range markedParts(now.places.marks[mark]) {
		marked = append(marked, part.Range)
	}
	marked = JoinRanges(marked)
	for _, piece := range pieces {
		words, stays := was.standingWords(now, mark.Type, piece, marked, sameBlock)
		if len(words) == 0 || len(ranges) > 0 && words[0].From < ranges[len(ranges)-1].To {
			return nil, false
		}
		ranges, lost = append(ranges, words...), lost || !stays
	}
	return ranges, lost
}

func (was editedText) standingWords(now editedText, markType string, piece PlacePart, marked []Range, sameBlock bool) (words []Range, stays bool) {
	block := was.order[sort.Search(len(was.order)-1, func(index int) bool { return piece.Range.To <= was.order[index].Content.To })]
	id := block.Node.ID()
	places := was.placesOf(piece, now, now.blocks[id], now.written)
	for _, place := range places {
		own, err := was.text.SameWords(piece.Range, piece.Marked, now.text, place.Range)
		if err == nil && len(own) > 0 && !slices.ContainsFunc(own, func(stretch Range) bool { return !withinOne(stretch, marked) }) {
			return own, true
		}
	}
	if len(places) != 1 || sameBlock && places[0].block.ID() != id || !MarkAllowedInTextblock(markType, places[0].block.Type) || len(was.placesOf(piece, was, was.blocks[id])) != 1 {
		return nil, false
	}
	own, err := was.text.SameWords(piece.Range, piece.Marked, now.text, places[0].Range)
	if err != nil {
		return nil, false
	}
	return own, false
}

type wordsPlace struct {
	Range
	block *Node
}

func (was editedText) placesOf(piece PlacePart, in editedText, among ...[]BlockSpan) []wordsPlace {
	var places []wordsPlace
	for _, blocks := range among {
		for _, block := range blocks {
			each, err := in.text.EachPlainIn(piece.Quote, block.Content)
			if err != nil {
				return nil
			}
			for _, place := range each {
				if in.text.EndsBetweenWordsAs(place, was.text, piece.Range) {
					places = append(places, wordsPlace{Range: place, block: block.Node})
				}
			}
		}
	}
	return places
}

type placedMark struct {
	Mark
	ref    MarkRef
	ranges []Range
}

func withMarksAt(doc *Node, placed []placedMark) *Node {
	bare := make(map[MarkRef][]Range, len(placed))
	for _, mark := range placed {
		bare[mark.ref] = nil
	}
	doc, _ = KeepMarksWithin(doc, bare)
	pieces := map[*Node][]*Node{}
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if node.Type == "text" {
			if marked := markedPieces(node, pos, end, placed); marked != nil {
				pieces[node] = marked
			}
		}
		return true
	})
	return withPieces(doc, pieces)
}

func markedPieces(node *Node, pos, end int, placed []placedMark) []*Node {
	cuts, covered := []int{pos, end}, false
	for _, mark := range placed {
		for _, at := range mark.ranges {
			if !overlap(at, Range{From: pos, To: end}) {
				continue
			}
			covered = true
			cuts = append(cuts, max(at.From, pos), min(at.To, end))
		}
	}
	if !covered {
		return nil
	}
	slices.Sort(cuts)
	cuts = slices.Compact(cuts)
	pieces := make([]*Node, 0, len(cuts)-1)
	rest := node.Text
	for index, from := range cuts[:len(cuts)-1] {
		to := cuts[index+1]
		width, _ := text.DisplayByte16(rest, to-from)
		marks := slices.Clone(node.Marks)
		for _, mark := range placed {
			if withinOne(Range{From: from, To: to}, mark.ranges) {
				marks = append(marks, Mark{Type: mark.Type, Attrs: cloneMarkAttrs(mark.Attrs)})
			}
		}
		pieces = appendTextPiece(pieces, rest[:width], marks)
		rest = rest[width:]
	}
	return pieces
}
