package pmdoc

import (
	"slices"
	"sort"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// PlaceKeeper puts the marks of comments, suggestions and asks back on the words that an edit wrote again. An edit writes the
// new text of a replacement without the marks of the old one, also where the two hold the same words.
//
// DistinctIDs answers whether each block of the document that the edit began with has a block id of its own. A keeper then
// searches, in a table, a list or a container that an edit changed, only the textblocks that differ, and else, or where
// DistinctIDs is nil, each changed block whole. Both answer the same. It asks only where the edit took a mark out, since the
// answer can cost a walk over the document. Reads is what the batch of the edit has read, or nil where it keeps nothing.
type PlaceKeeper struct {
	Reads       *NodeReads
	DistinctIDs func() bool
}

// KeepPlaces returns after, which one operation made of before, with the marks on the words that the operation wrote again.
//
// A mark that no longer covers all its text goes back on it where that text, in each textblock that held some, stood exactly
// once there, and stands exactly once in the block of that id and the blocks that the edit made, taken together, in the same
// order. A text that is a part of longer words does not count, unless it was one before. In a block of the same id with the
// same text, a mark keeps its offset, however often its words stand there. An accept changes the words that a suggestion
// stands on, so a suggestion goes back only at its offset, and only where each textblock that held some of it reads as it did,
// with the same links, images, footnotes and formatting. Every other mark stays as the edit left it.
//
// After shares each block that it does not change with its answer.
func (k PlaceKeeper) KeepPlaces(before, after *Node) *Node {
	return k.keep(before, after, false)
}

// KeepLostPlaces is KeepPlaces for an edit of several operations, where one takes the words out and a later one writes them
// again. It puts words back only in the block that held them, and only for a mark of which the changed blocks hold nothing
// but whole pieces at their own place.
func (k PlaceKeeper) KeepLostPlaces(before, after *Node) *Node {
	return k.keep(before, after, true)
}

func (k PlaceKeeper) keep(before, after *Node, lostAlone bool) *Node {
	changes := changesOfBlocks(before.Children, after.Children, k.Reads)
	marks := marksToSeek(changes)
	if len(marks) == 0 {
		return after
	}
	beside, narrow := k.unitsBeside(changes, marks)
	if !narrow {
		changes.olds, changes.nexts = nil, nil
	}
	rows := make([]PlaceRow, len(marks))
	for index, mark := range marks {
		rows[index].Mark = mark
	}
	made := changes.nextTree(after, beside)
	was, now := newEditedText(changes.oldTree(before, beside), rows), newEditedText(made, rows)
	for _, block := range now.order {
		if _, held := was.blocks[block.Node.ID()]; !held {
			now.written = append(now.written, block)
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
	return changes.put(after, beside, made, withMarksAt(made, placed))
}

func marksToSeek(changes *changedChildren) []MarkRef {
	var marks []MarkRef
	sought := map[MarkRef]bool{}
	changes.eachTakenOut(func(unit *Node, reads *NodeReads) {
		for _, mark := range reads.marksIn(unit).marks {
			if _, seen := sought[mark.MarkRef]; !seen && anchorMarkTypes[mark.Type] {
				sought[mark.MarkRef] = true
				marks = append(marks, mark.MarkRef)
			}
		}
	})
	return marks
}

func (k PlaceKeeper) unitsBeside(changes *changedChildren, marks []MarkRef) (beside map[*Node]bool, narrow bool) {
	if k.DistinctIDs == nil || !k.DistinctIDs() {
		return nil, false
	}
	beside, narrow = map[*Node]bool{}, true
	changes.eachLeftAlone(func(unit *Node, reads *NodeReads) {
		if !narrow {
			return
		}
		holds, unnamed := holdsAnyMark(unit, marks, reads)
		narrow = !unnamed
		if holds {
			beside[unit] = true
		}
	})
	return beside, narrow
}

func holdsAnyMark(unit *Node, marks []MarkRef, reads *NodeReads) (holds, unnamed bool) {
	if reads != nil {
		runs := reads.marksIn(unit)
		return slices.ContainsFunc(runs.marks, func(mark markRunSpan) bool { return slices.Contains(marks, mark.MarkRef) }), runs.unnamed
	}
	Walk(unit, func(node *Node) bool {
		unnamed = unnamed || isTextblock(node.Type) && node.ID() == ""
		for _, mark := range node.Marks {
			holds = holds || anchorMarkTypes[mark.Type] && slices.Contains(marks, MarkRef{Type: mark.Type, ID: mark.Attrs.ID().Value()})
		}
		return true
	})
	return holds, unnamed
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
		switch {
		case isTextblock(node.Type):
			edited.order = append(edited.order, BlockSpan{Node: node, Content: Range{From: pos + 1, To: pos + 1}})
		case node.Type == "text" && len(edited.order) > 0:
			edited.order[len(edited.order)-1].Content.To = end
		}
		return true
	})
	for _, span := range edited.order {
		edited.blocks[span.Node.ID()] = append(edited.blocks[span.Node.ID()], span)
	}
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
	var standing []Range
	for _, piece := range pieces {
		words, stays := was.standingWords(now, mark.Type, piece, marked, sameBlock)
		if len(words) == 0 || len(ranges) > 0 && words[0].From < ranges[len(ranges)-1].To {
			return nil, false
		}
		ranges, lost = append(ranges, words...), lost || !stays
		if stays {
			standing = append(standing, words...)
		}
	}
	if sameBlock && slices.ContainsFunc(marked, func(left Range) bool { return !overlapsAny(left, standing) }) {
		return nil, false
	}
	return ranges, lost
}

func (was editedText) standingWords(now editedText, markType string, piece PlacePart, marked []Range, sameBlock bool) (words []Range, stays bool) {
	block := was.order[sort.Search(len(was.order)-1, func(index int) bool { return piece.Range.To <= was.order[index].Content.To })]
	id := block.Node.ID()
	if next, same := was.readsAsBefore(now, block, markType); same {
		own, err := was.text.SameWords(block.Content, piece.Marked, now.text, next.Content)
		stays = allWithin(own, marked)
		if err != nil || !stays && !MarkAllowedInTextblock(markType, next.Node.Type) {
			return nil, false
		}
		return own, stays
	}
	if markType == "proofSuggestion" {
		return nil, false
	}
	places := was.placesOf(piece, now, now.blocks[id], now.written)
	for _, place := range places {
		own, err := was.text.SameWords(piece.Range, piece.Marked, now.text, place.Range)
		if err == nil && len(own) > 0 && allWithin(own, marked) {
			return own, true
		}
	}
	if len(places) != 1 || sameBlock && places[0].block.Node.ID() != id || !MarkAllowedInTextblock(markType, places[0].block.Node.Type) || len(was.placesOf(piece, was, was.blocks[id])) != 1 {
		return nil, false
	}
	own, err := was.text.SameWords(piece.Range, piece.Marked, now.text, places[0].Range)
	if err != nil {
		return nil, false
	}
	return own, false
}

func (was editedText) readsAsBefore(now editedText, block BlockSpan, markType string) (next BlockSpan, same bool) {
	id := block.Node.ID()
	if id == "" || len(was.blocks[id]) != 1 || len(now.blocks[id]) != 1 {
		return BlockSpan{}, false
	}
	next = now.blocks[id][0]
	if markType == "proofSuggestion" {
		return next, block.Node.RendersAs(next.Node)
	}
	before, err := was.text.textIn(block.Content)
	if err != nil {
		return BlockSpan{}, false
	}
	after, err := now.text.textIn(next.Content)
	return next, err == nil && slices.Equal(before.units, after.units)
}

func allWithin(stretches, ranges []Range) bool {
	return !slices.ContainsFunc(stretches, func(stretch Range) bool { return !withinOne(stretch, ranges) })
}

func overlapsAny(r Range, ranges []Range) bool {
	return slices.ContainsFunc(ranges, func(other Range) bool { return overlap(r, other) })
}

type wordsPlace struct {
	Range
	block BlockSpan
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
					places = append(places, wordsPlace{Range: place, block: block})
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
