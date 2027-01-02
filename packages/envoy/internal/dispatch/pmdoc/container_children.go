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
	if opensWithAParagraph(after.Type) && (leavesOutItsFirst(before.Children) || leavesOutItsFirst(after.Children)) {
		return nil, nil, false
	}
	changed := changedStretches(keptInOrder(before.Children, after.Children, (*Node).EqualWithBlockIDs))
	for _, window := range withNeighbours(changed, len(after.Children), func(child int) bool { return writtenClass(after.Children[child]) == 0 }) {
		old, next = appendSpan(old, window.old), appendSpan(next, window.next)
	}
	return withEnds(old, before.Children), withEnds(next, after.Children), true
}

func leavesOutItsFirst(children []*Node) bool {
	return len(children) > 1 && writtenClass(children[0]) == blockEmptyParagraph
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

func withEnds(read []int, children []*Node) []int {
	if len(read) == 0 || read[0] > 0 {
		read = slices.Insert(read, 0, 0)
	}
	first, unread := len(children)-1, read[len(read)-1]+1
	for first > unread && writtenClass(children[first]) != 0 {
		first--
	}
	return appendSpan(read, blockSpan{max(first, unread), len(children)})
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
	ends := make([]int, 0, len(children))
	for at := 1 + sort.Search(len(d.offsets), func(index int) bool { return d.offsets[index].From >= from }); at < len(d.offsets) && d.offsets[at].From < to; at++ {
		offset := d.offsets[at]
		if last := len(ends) - 1; last >= 0 && offset.From <= ends[last] {
			continue
		}
		if len(ends) == len(children) || offset.ID != children[len(ends)].ID() {
			return nil
		}
		ends = append(ends, offset.To)
	}
	if len(ends) == 0 || len(ends) != len(children) {
		return nil
	}
	ends[len(ends)-1] = to
	return ends
}
