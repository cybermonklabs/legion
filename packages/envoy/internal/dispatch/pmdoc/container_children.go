package pmdoc

import (
	"slices"
	"sort"
	"strings"
)

// childrenToRead answers which children of a typed container speak for the whole of it after an edit:
// the first, the last and the changed ones, each with the next written child on both sides that is no
// list, because the marker of a list follows the lists before it.
func childrenToRead(before, after *Node) (old, next []int, ok bool) {
	if before == nil || before.Type != after.Type || len(before.Children) == 0 || len(after.Children) == 0 {
		return nil, nil, false
	}
	if _, typed := typedBlock(after.Type); !typed {
		return nil, nil, false
	}
	changed := changedStretches(keptInOrder(before.Children, after.Children, (*Node).EqualWithBlockIDs))
	for _, window := range withNeighbours(changed, len(after.Children), func(child int) bool { return writtenClass(after.Children[child]) == 0 }) {
		old, next = appendSpan(old, window.old), appendSpan(next, window.next)
	}
	return withEnds(old, len(before.Children)), withEnds(next, len(after.Children)), true
}

func changedStretches(was, now []bool) (changed []changedWindow) {
	old, next := 0, 0
	for old < len(was) || next < len(now) {
		stretch := changedWindow{blockSpan{old, old}, blockSpan{next, next}}
		for stretch.old.end < len(was) && !was[stretch.old.end] {
			stretch.old.end++
		}
		for stretch.next.end < len(now) && !now[stretch.next.end] {
			stretch.next.end++
		}
		old, next = stretch.old.end, stretch.next.end
		if !stretch.old.empty() || !stretch.next.empty() {
			changed = append(changed, stretch)
			continue
		}
		old, next = old+1, next+1
	}
	return changed
}

func appendSpan(children []int, span blockSpan) []int {
	for child := span.first; child < span.end; child++ {
		children = append(children, child)
	}
	return children
}

func withEnds(children []int, count int) []int {
	if len(children) == 0 || children[0] > 0 {
		children = slices.Insert(children, 0, 0)
	}
	if last := count - 1; children[len(children)-1] < last {
		children = append(children, last)
	}
	return children
}

func containerOfChildren(container *Node, children []int) *Node {
	small := *container
	small.Children = make([]*Node, len(children))
	for index, child := range children {
		small.Children[index] = container.Children[child]
	}
	return &small
}

func (kept *PairReads) sharesFence(blocks ...*Node) bool {
	if blocks[0].Type == "table" {
		return true
	}
	fence := kept.fence(blocks[0])
	return !slices.ContainsFunc(blocks[1:], func(block *Node) bool { return kept.fence(block) != fence })
}

type textSpan struct{ from, to int }

func (d laidOut) childSpans(block int) []textSpan {
	from, to := d.layout.start(block), int(d.layout.ends[block])
	children := d.tree.Children[block].Children
	spans := make([]textSpan, 0, len(children))
	end := from
	for at := 1 + sort.Search(len(d.offsets), func(index int) bool { return d.offsets[index].From >= from }); at < len(d.offsets) && d.offsets[at].From < to; at++ {
		offset := d.offsets[at]
		if len(spans) > 0 && offset.From <= end {
			continue
		}
		if len(spans) == len(children) || offset.ID != children[len(spans)].ID() {
			return nil
		}
		spans, end = append(spans, textSpan{offset.From, offset.To}), offset.To
	}
	if len(spans) != len(children) {
		return nil
	}
	return spans
}

func (d laidOut) ofChildren(block int, children []int) (part documentText, same []string, ok bool) {
	spans := d.childSpans(block)
	if spans == nil {
		return documentText{}, nil, false
	}
	opening := d.markdown[d.layout.start(block):spans[0].from]
	end := d.markdown[spans[len(spans)-1].to:d.layout.ends[block]]
	same = []string{opening[:len(opening)-len(strings.TrimLeft(opening, ":"))], end}
	var text strings.Builder
	text.WriteString(opening)
	for index, child := range children {
		if index > 0 {
			text.WriteString("\n\n")
			if previous := children[index-1]; child > previous+1 {
				same = append(same, d.markdown[spans[previous].to:spans[child].from])
			}
		}
		text.WriteString(d.markdown[spans[child].from:spans[child].to])
	}
	text.WriteString(end)
	return documentText{doc: containerOfChildren(d.tree.Children[block], children), markdown: text.String()}, same, true
}
