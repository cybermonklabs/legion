package pmdoc

import (
	"slices"
	"sort"
)

func childrenToRead(before, after *Node) (old, next []int, ok bool) {
	if before == nil || before.Type != after.Type || len(before.Children) == 0 || len(after.Children) == 0 {
		return nil, nil, false
	}
	if _, typed := typedBlock(after.Type); !typed {
		return nil, nil, false
	}
	if opensWithAParagraph(after.Type) && (leavesOutItsFirst(before) || leavesOutItsFirst(after)) {
		return nil, nil, false
	}
	last := changedWindow{blockSpan{len(before.Children), len(before.Children)}, blockSpan{len(after.Children), len(after.Children)}}
	changed := append(changedStretches(keptInOrder(before.Children, after.Children, (*Node).EqualWithBlockIDs)), last)
	windows := withNeighbours(changed, len(after.Children), func(child int) bool { return writtenClass(after.Children[child]) == 0 })
	if windows[0].next.first > 0 {
		old, next = []int{0}, []int{0}
	}
	for _, window := range windows {
		old, next = appendSpan(old, window.old), appendSpan(next, window.next)
	}
	return old, next, true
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

func (r *NodeReads) changedChildren(before, after *Node) (was, now *Node, ok bool) {
	old, next, ok := childrenToRead(before, after)
	if !ok || len(next) == len(after.Children) {
		return nil, nil, false
	}
	for child, read := 0, next; child < len(after.Children); child++ {
		if len(read) > 0 && read[0] == child {
			read = read[1:]
		} else if r.holdsAny(after.Children[child], holdsPadding, r.padsOrRefuses) {
			return nil, nil, false
		}
	}
	was, now = blockOfParts(before, old), blockOfParts(after, next)
	return was, now, r.sharesFence(after, before, was, now)
}

func (r *NodeReads) padsOrRefuses(node *Node) bool {
	return node.Type == "frontmatter" || node.Type == "table" && !plainTable(node, r)
}

func (r *NodeReads) sharesFence(blocks ...*Node) bool {
	if blocks[0].Type == "table" {
		return true
	}
	fence := r.fence(blocks[0])
	return !slices.ContainsFunc(blocks[1:], func(block *Node) bool { return r.fence(block) != fence })
}

func (r *NodeReads) fence(container *Node) int {
	colons := 0
	for _, child := range container.Children {
		colons = max(colons, r.of(child, readColons, func(kept *nodeRead) {
			countTreeWork(1)
			kept.colons = closingColonsIn(child, 0)
		}).colons)
	}
	return fenceAbove(colons)
}

func (d laidOut) childEnds(from, to int, children []*Node) []int {
	offsets := d.childOffsets(from, to, children)
	if offsets == nil {
		return nil
	}
	ends := make([]int, len(offsets))
	for index, offset := range offsets {
		ends[index] = offset.To
	}
	ends[len(ends)-1] = to
	return ends
}

func (d laidOut) childOffsets(from, to int, children []*Node) []BlockOffset {
	offsets := make([]BlockOffset, 0, len(children))
	for at := 1 + sort.Search(len(d.offsets), func(index int) bool { return d.offsets[index].From >= from }); at < len(d.offsets) && d.offsets[at].From < to; at++ {
		offset := d.offsets[at]
		if last := len(offsets) - 1; last >= 0 && offset.From <= offsets[last].To {
			continue
		}
		if len(offsets) == len(children) || offset.ID != children[len(offsets)].ID() {
			return nil
		}
		offsets = append(offsets, offset)
	}
	if len(offsets) == 0 || len(offsets) != len(children) {
		return nil
	}
	return offsets
}
