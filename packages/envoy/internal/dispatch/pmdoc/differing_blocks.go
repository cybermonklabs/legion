package pmdoc

import "iter"

// DifferingBlocks is before and after with only the top-level blocks that a check of what an edit changed has to
// read: each block that is not one node in both, and each block of both that holds a typed block under one of ids, or
// under an id that a typed block of the first kind also has. A block that moved is of the first kind.
//
// A check that compares typed blocks by their ids answers for these what it answers for the two documents, where
// after holds each id once. Of two blocks that share an id in both documents, it could find one changed that no edit
// changed.
//
// The two documents are valid. They are answered as they are where one is nil or where they share no block.
func DifferingBlocks(before, after *Node, ids ...string) (was, now *Node) {
	if before == nil || after == nil {
		return before, after
	}
	runs := sharedRuns(before.Children, after.Children)
	if len(runs) == 0 {
		return before, after
	}
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	was, now = &Node{Type: before.Type}, &Node{Type: after.Type}
	for old, next := range besideRuns(runs, before.Children, after.Children) {
		for _, blocks := range [2][]*Node{old, next} {
			for _, block := range blocks {
				walkTypedBlocks(block, func(node *Node) bool {
					wanted[nulAsReplacement(node.ID())] = true
					return true
				})
			}
		}
	}
	behind := runs
	for old, next := range besideRuns(runs, before.Children, after.Children) {
		was.Children, now.Children = append(was.Children, old...), append(now.Children, next...)
		if len(behind) == 0 || len(wanted) == 0 {
			continue
		}
		for _, block := range after.Children[behind[0].after:][:behind[0].blocks] {
			if holdsTypedBlock(block, wanted) {
				was.Children, now.Children = append(was.Children, block), append(now.Children, block)
			}
		}
		behind = behind[1:]
	}
	return was, now
}

type sharedRun struct{ before, after, blocks int }

func sharedRuns(before, after []*Node) (runs []sharedRun) {
	add := func(was, now, blocks int) {
		last := len(runs) - 1
		switch {
		case blocks == 0:
		case last >= 0 && runs[last].before+runs[last].blocks == was && runs[last].after+runs[last].blocks == now:
			runs[last].blocks += blocks
		default:
			runs = append(runs, sharedRun{before: was, after: now, blocks: blocks})
		}
	}
	behind := 0
	for behind < min(len(before), len(after)) && before[len(before)-1-behind] == after[len(after)-1-behind] {
		behind++
	}
	first, old, next := 0, len(before)-behind, len(after)-behind
	for ; first < min(old, next); first++ {
		if before[first] == after[first] {
			add(first, first, 1)
		} else if id := before[first].ID(); id == "" || id != after[first].ID() {
			break
		}
	}
	for index, partner := range partnersOf(before[first:old], after[first:next], func(block *Node) *Node { return block }) {
		if partner >= 0 {
			add(first+index, first+partner, 1)
		}
	}
	add(old, next, behind)
	return runs
}

func besideRuns(runs []sharedRun, before, after []*Node) iter.Seq2[[]*Node, []*Node] {
	return func(yield func(old, next []*Node) bool) {
		was, now := 0, 0
		for _, run := range runs {
			if !yield(before[was:run.before], after[now:run.after]) {
				return
			}
			was, now = run.before+run.blocks, run.after+run.blocks
		}
		yield(before[was:], after[now:])
	}
}

// WalkTypedBlocks calls visit with each typed block of doc in document order, until visit answers false. It reads no
// text and no table, whose cells hold a paragraph alone. doc is valid.
func WalkTypedBlocks(doc *Node, visit func(block *Node) bool) {
	if doc != nil {
		walkTypedBlocks(doc, visit)
	}
}

func walkTypedBlocks(node *Node, visit func(block *Node) bool) bool {
	countTreeWork(1)
	if IsTypedBlock(node.Type) && !visit(node) {
		return false
	}
	if node.Type == "table" || node.Type == "text" || isTextblock(node.Type) {
		return true
	}
	for _, child := range node.Children {
		if !walkTypedBlocks(child, visit) {
			return false
		}
	}
	return true
}

func holdsTypedBlock(node *Node, ids map[string]bool) bool {
	return !walkTypedBlocks(node, func(block *Node) bool { return !ids[nulAsReplacement(block.ID())] })
}
