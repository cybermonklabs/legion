package pmdoc

import "slices"

type unitSide int

const (
	unitTakenOut unitSide = iota
	unitWritten
	unitLeftAlone
)

// changedChildren tells which of the children of a block, or of the blocks of a document, an edit took out and which it
// wrote. Olds and nexts hold, by its place before and after, the children of a block that stands for the one of its type that
// stood there, so that only the textblocks that differ count as changed. Reads is what a batch keeps of the children.
type changedChildren struct {
	reads         *NodeReads
	before, after []*Node
	out, written  []bool
	olds, nexts   map[int]*changedChildren
	ofDocument    bool
}

// changesOfBlocks compares the blocks of two documents. A block that only moved counts as left alone.
func changesOfBlocks(before, after []*Node, reads *NodeReads) *changedChildren {
	first, end := ChangedBlocks(before, after)
	old := make(map[*Node]bool, end-first)
	for _, block := range before[first : len(before)-len(after)+end] {
		old[block] = true
	}
	moved := map[*Node]bool{}
	for _, block := range after[first:end] {
		if old[block] {
			moved[block] = true
		}
	}
	changes := changesOf(before, after, moved, reads)
	changes.ofDocument = true
	return changes
}

func changesOf(before, after []*Node, moved map[*Node]bool, reads *NodeReads) *changedChildren {
	c := &changedChildren{
		reads: reads, before: before, after: after, out: make([]bool, len(before)), written: make([]bool, len(after)),
		olds: map[int]*changedChildren{}, nexts: map[int]*changedChildren{},
	}
	first, end := ChangedBlocks(before, after)
	same := func(was, now *Node) bool { return was == now || was.EqualWithBlockIDs(now) }
	stretches := changedStretches(keptInOrder(before[first:len(before)-len(after)+end], after[first:end], same))
	c.before = withKeptAs(before, after, first, stretches)
	for _, stretch := range stretches {
		for at := first + stretch.old.first; at < first+stretch.old.end; at++ {
			c.out[at] = !moved[before[at]]
		}
		for at := first + stretch.next.first; at < first+stretch.next.end; at++ {
			c.written[at] = !moved[after[at]]
		}
		if stretch.old.end-stretch.old.first != stretch.next.end-stretch.next.first {
			continue
		}
		for old, next := first+stretch.old.first, first+stretch.next.first; next < first+stretch.next.end; old, next = old+1, next+1 {
			was, now := before[old], after[next]
			if c.out[old] && c.written[next] && was.Type == now.Type && !isTextblock(now.Type) && len(now.Children) > 0 {
				countTreeWork(2)
				inside := changesOf(was.Children, now.Children, nil, reads.inside(now))
				c.olds[old], c.nexts[next] = inside, inside
			}
		}
	}
	return c
}

// withKeptAs is before with the child of after in place of each equal one from first on, so that both sides name a child that
// an edit left alone by one node.
func withKeptAs(before, after []*Node, first int, stretches []changedWindow) []*Node {
	kept := before
	old, next := first, first
	until := func(end int) {
		for ; old < end; old, next = old+1, next+1 {
			if before[old] == after[next] {
				continue
			}
			if &kept[0] == &before[0] {
				kept = slices.Clone(before)
			}
			kept[old] = after[next]
		}
	}
	for _, stretch := range stretches {
		until(first + stretch.old.first)
		old, next = first+stretch.old.end, first+stretch.next.end
	}
	until(len(before))
	return kept
}

// eachUnit visits each unit that differs, and each that an edit left alone in a block that it changed.
func (c *changedChildren) eachUnit(visit func(unit *Node, side unitSide, reads *NodeReads)) {
	for index, unit := range c.before {
		switch inside := c.olds[index]; {
		case inside != nil:
			inside.eachUnit(visit)
		case c.out[index]:
			visit(unit, unitTakenOut, c.reads)
		}
	}
	for index, unit := range c.after {
		switch {
		case c.nexts[index] != nil:
		case c.written[index]:
			visit(unit, unitWritten, c.reads)
		case !c.ofDocument:
			visit(unit, unitLeftAlone, c.reads)
		}
	}
}

func (c *changedChildren) oldTree(of *Node, beside map[*Node]bool) *Node {
	return treeOfChanges(of, c.before, c.out, beside, func(index int, child *Node) *Node {
		if inside := c.olds[index]; inside != nil {
			return inside.oldTree(child, beside)
		}
		return child
	})
}

func (c *changedChildren) nextTree(of *Node, beside map[*Node]bool) *Node {
	return treeOfChanges(of, c.after, c.written, beside, func(index int, child *Node) *Node {
		if inside := c.nexts[index]; inside != nil {
			return inside.nextTree(child, beside)
		}
		return child
	})
}

func treeOfChanges(of *Node, children []*Node, differs []bool, beside map[*Node]bool, read func(index int, child *Node) *Node) *Node {
	tree := &Node{Type: of.Type, Attrs: of.Attrs}
	for index, child := range children {
		if differs[index] || beside[child] {
			tree.Children = append(tree.Children, read(index, child))
		}
	}
	return tree
}

// put returns after with what to holds in place of from, which nextTree made of after.
func (c *changedChildren) put(after *Node, beside map[*Node]bool, from, to *Node) *Node {
	if from == to {
		return after
	}
	out := *after
	out.Children = slices.Clone(after.Children)
	at := 0
	for index, child := range after.Children {
		if !c.written[index] && !beside[child] {
			continue
		}
		if inside := c.nexts[index]; inside != nil {
			out.Children[index] = inside.put(child, beside, from.Children[at], to.Children[at])
		} else if from.Children[at] != to.Children[at] {
			out.Children[index] = to.Children[at]
		}
		at++
	}
	return &out
}
