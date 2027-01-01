package pmdoc

import (
	"slices"
	"sort"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// KeepMarksWithin returns doc with each mark that kept names off all text outside its ranges, or false where no such text
// carries one. The document it returns shares each unchanged node with doc.
func KeepMarksWithin(doc *Node, kept map[MarkRef][]Range) (*Node, bool) {
	joined := make(map[MarkRef][]Range, len(kept))
	for mark, ranges := range kept {
		joined[mark] = JoinRanges(ranges)
	}
	pieces := map[*Node][]*Node{}
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if node.Type == "text" {
			if left := keptPieces(node, pos, end, joined); left != nil {
				pieces[node] = left
			}
		}
		return true
	})
	if len(pieces) == 0 {
		return doc, false
	}
	return withPieces(doc, pieces), true
}

// PlacedMark is a mark and the stretch of a document whose text it goes on.
type PlacedMark struct {
	Range
	Mark Mark
}

// WithMarks returns doc with each of marks on the text of its range. A mark whose range reaches into text that cannot hold it goes
// nowhere, and refused says why, by its index in marks. A range without text gets no mark. The document it returns shares each
// unchanged node with doc.
func WithMarks(doc *Node, marks []PlacedMark) (marked *Node, refused map[int]*MarkNotAllowedError) {
	refused = map[int]*MarkNotAllowedError{}
	order := make([]int, len(marks))
	for index := range marks {
		order[index] = index
	}
	slices.SortStableFunc(order, func(one, other int) int { return marks[one].From - marks[other].From })
	type markedText struct {
		node     *Node
		pos, end int
		marks    []int
	}
	var texts []markedText
	var reaching []int
	textblock, next := "", 0
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if isTextblock(node.Type) {
			textblock = node.Type
		} else if !isInlineNodeType(node.Type) {
			textblock = ""
		}
		if node.Type != "text" {
			return true
		}
		reaching = slices.DeleteFunc(reaching, func(index int) bool { return marks[index].To <= pos })
		for ; next < len(order) && marks[order[next]].From < end; next++ {
			if marks[order[next]].To > pos {
				reaching = append(reaching, order[next])
			}
		}
		for _, index := range reaching {
			if refused[index] == nil && !MarkAllowedInTextblock(marks[index].Mark.Type, textblock) {
				refused[index] = &MarkNotAllowedError{Mark: marks[index].Mark.Type, Textblock: textblock, At: pos}
			}
		}
		if len(reaching) > 0 {
			texts = append(texts, markedText{node, pos, end, slices.Clone(reaching)})
		}
		return true
	})
	pieces := make(map[*Node][]*Node, len(texts))
	for _, text := range texts {
		waiting := slices.DeleteFunc(text.marks, func(index int) bool { return refused[index] != nil })
		if len(waiting) == 0 {
			continue
		}
		cuts := make([]int, 0, 2*len(waiting))
		for _, index := range waiting {
			cuts = append(cuts, marks[index].From, marks[index].To)
		}
		var on []int
		pieces[text.node] = cutTextAt(text.node, text.pos, text.end, cuts, func(piece Range) []Mark {
			on = slices.DeleteFunc(on, func(index int) bool { return marks[index].To <= piece.From })
			for len(waiting) > 0 && marks[waiting[0]].From <= piece.From {
				on, waiting = append(on, waiting[0]), waiting[1:]
			}
			carried := slices.Clone(text.node.Marks)
			for _, index := range on {
				if own := marks[index].Mark; !containsSameMark(carried, own) {
					carried = append(carried, Mark{Type: own.Type, Attrs: cloneMarkAttrs(own.Attrs)})
				}
			}
			return carried
		})
	}
	return withPieces(doc, pieces), refused
}

func cutTextAt(node *Node, pos, end int, cuts []int, marks func(piece Range) []Mark) []*Node {
	cuts = append(slices.DeleteFunc(cuts, func(cut int) bool { return cut <= pos || end <= cut }), pos, end)
	slices.Sort(cuts)
	cuts = slices.Compact(cuts)
	pieces := make([]*Node, 0, len(cuts)-1)
	rest := node.Text
	for index, from := range cuts[:len(cuts)-1] {
		to := cuts[index+1]
		width, _ := text.DisplayByte16(rest, to-from)
		pieces = appendTextPiece(pieces, rest[:width], marks(Range{From: from, To: to}))
		rest = rest[width:]
	}
	return pieces
}

func withPieces(node *Node, pieces map[*Node][]*Node) *Node {
	children := make([]*Node, 0, len(node.Children)+1)
	changed := false
	for _, child := range node.Children {
		if left := pieces[child]; left != nil {
			children, changed = append(children, left...), true
			continue
		}
		next := withPieces(child, pieces)
		children, changed = append(children, next), changed || next != child
	}
	if !changed {
		return node
	}
	copied := *node
	copied.Children = joinTexts(children)
	return &copied
}

func keptPieces(node *Node, pos, end int, joined map[MarkRef][]Range) []*Node {
	keeps := func(mark Mark, piece Range) bool {
		ranges, named := joined[MarkRef{Type: mark.Type, ID: mark.Attrs.ID().Value()}]
		return !named || withinOne(piece, ranges)
	}
	if !slices.ContainsFunc(node.Marks, func(mark Mark) bool { return !keeps(mark, Range{From: pos, To: end}) }) {
		return nil
	}
	var cuts []int
	for _, mark := range node.Marks {
		ranges := joined[MarkRef{Type: mark.Type, ID: mark.Attrs.ID().Value()}]
		for at := sort.Search(len(ranges), func(index int) bool { return pos < ranges[index].To }); at < len(ranges) && ranges[at].From < end; at++ {
			cuts = append(cuts, ranges[at].From, ranges[at].To)
		}
	}
	return cutTextAt(node, pos, end, cuts, func(piece Range) []Mark {
		return slices.DeleteFunc(slices.Clone(node.Marks), func(mark Mark) bool { return !keeps(mark, piece) })
	})
}
