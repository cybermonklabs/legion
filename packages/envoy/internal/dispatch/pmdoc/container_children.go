package pmdoc

import (
	"slices"
	"sort"
	"strings"
)

func childrenToRead(before, after *Node) (old, next []int, ok bool) {
	if before == nil || before.Type != after.Type || len(before.Children) == 0 || len(after.Children) == 0 {
		return nil, nil, false
	}
	if _, typed := typedBlock(after.Type); !typed {
		return nil, nil, false
	}
	if opensWithAParagraph(after.Type) && (opensWithUnwrittenParagraph(before) || opensWithUnwrittenParagraph(after)) {
		return nil, nil, false
	}
	changed := changedStretches(keptInOrder(before.Children, after.Children))
	for _, window := range withNeighbours(changed, len(after.Children), func(child int) bool { return writtenClass(after.Children[child]) == 0 }) {
		old, next = appendSpan(old, window.old), appendSpan(next, window.next)
	}
	return withEnds(old, before.Children), withEnds(next, after.Children), true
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

func mayMeet(before, after blockFlags) bool {
	return before != 0 && after != 0 && (before == after || (before|after)&blockEmptyParagraph != 0)
}

func withEnds(read []int, children []*Node) []int {
	if len(read) == 0 || read[0] > 0 {
		read = slices.Insert(read, 0, 0)
	}
	last := len(children) - 1
	for at := read[len(read)-1]; at < last && mayMeet(writtenClass(children[at]), writtenClass(children[last])); at++ {
		read = append(read, at+1)
	}
	if read[len(read)-1] < last {
		read = append(read, last)
	}
	return read
}

func containerOfChildren(container *Node, children []int) *Node {
	small := *container
	small.Children = make([]*Node, len(children))
	for index, child := range children {
		small.Children[index] = container.Children[child]
	}
	return &small
}

func sharesFence(blocks ...*Node) bool {
	if blocks[0].Type == "table" {
		return true
	}
	fence := typedFence(blocks[0], 0)
	return !slices.ContainsFunc(blocks[1:], func(block *Node) bool { return typedFence(block, 0) != fence })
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
			previous := children[index-1]
			between := d.markdown[spans[previous].to:spans[child].from]
			if child > previous+1 {
				same, between = append(same, between), "\n\n"
			}
			text.WriteString(between)
		}
		text.WriteString(d.markdown[spans[child].from:spans[child].to])
	}
	text.WriteString(end)
	return documentText{doc: containerOfChildren(d.tree.Children[block], children), markdown: text.String()}, same, true
}
