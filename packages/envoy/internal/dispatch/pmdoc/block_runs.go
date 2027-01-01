package pmdoc

import "slices"

// RenderedDocument is a document with what rendering it gave: Tree is the document as it was
// rendered, and Markdown, Offsets and Layout are what RenderWithLayout answered for it. Schema is
// the mark that ServedSchema gave before Tree was read. A document can have no Layout, and Schema
// then still says which schema its Markdown was written under. Token is the edit token of Tree, or
// empty where nobody has made it.
//
// RunsTo and Layout.Splice both read Tree after an edit, so nothing may change it. An edit works on
// a tree of its own.
type RenderedDocument struct {
	Tree     *Node
	Token    string
	Markdown string
	Offsets  []BlockOffset
	Layout   *Layout
	Schema   Schema
}

// RunsTo is what an edit that made after of the rendered document did to its top-level blocks, as
// Layout.Splice takes it. Two blocks are one if they have the same id and stand in the same order
// in both documents. That one is kept if nothing in it differs, ids included, and changed if
// anything does. Each other block was deleted or inserted. So a block that moved is deleted and
// inserted, and as few blocks as possible count as moved. A block without an id matches none. Of the
// blocks that share an id, only the first can match, outside the blocks that both documents begin or
// end with.
func (d *RenderedDocument) RunsTo(after *Node) []BlockRun {
	return blockRuns(d.Tree.Children, after.Children)
}

func blockRuns(before, after []*Node) (runs []BlockRun) {
	add := func(edit BlockEdit, blocks int) {
		if blocks > 0 {
			runs = AppendBlockRun(runs, edit, blocks)
		}
	}
	first, last := sameEnds(before, after)
	add(BlockKept, first)
	next := first
	for index, partner := range partnersOf(before[first:len(before)-last], after[first:len(after)-last]) {
		if partner < 0 {
			add(BlockDeleted, 1)
			continue
		}
		partner += first
		add(BlockInserted, partner-next)
		edit := BlockChanged
		if before[first+index].EqualWithBlockIDs(after[partner]) {
			edit = BlockKept
		}
		add(edit, 1)
		next = partner + 1
	}
	add(BlockInserted, len(after)-last-next)
	add(BlockKept, last)
	return runs
}

func sameEnds(before, after []*Node) (first, last int) {
	same := func(before, after *Node) bool {
		return before.ID() != "" && before.ID() == after.ID() && before.EqualWithBlockIDs(after)
	}
	both := min(len(before), len(after))
	for first < both && same(before[first], after[first]) {
		first++
	}
	for last < both-first && same(before[len(before)-1-last], after[len(after)-1-last]) {
		last++
	}
	return first, last
}

func partnersOf(before, after []*Node) []int {
	first, places := firstPlaces(before), firstPlaces(after)
	partners, previous := make([]int, len(before)), make([]int, len(before))
	var ends []int
	for old, block := range before {
		partners[old] = -1
		place, found := places[block.ID()]
		if !found || first[block.ID()] != old {
			continue
		}
		partners[old] = place
		shorter, _ := slices.BinarySearchFunc(ends, place, func(end, place int) int { return partners[end] - place })
		previous[old] = -1
		if shorter > 0 {
			previous[old] = ends[shorter-1]
		}
		if shorter == len(ends) {
			ends = append(ends, old)
		} else {
			ends[shorter] = old
		}
	}
	last := -1
	if len(ends) > 0 {
		last = ends[len(ends)-1]
	}
	for old := len(before) - 1; old >= 0; old-- {
		if old == last {
			last = previous[old]
		} else {
			partners[old] = -1
		}
	}
	return partners
}

func firstPlaces(blocks []*Node) map[string]int {
	places := make(map[string]int, len(blocks))
	for index, block := range blocks {
		if _, found := places[block.ID()]; !found && block.ID() != "" {
			places[block.ID()] = index
		}
	}
	return places
}

const keptReach = 64

// keptInOrder marks the rows or children of one block that are the same before and after an edit, and
// that stand in one order in both. Behind more than keptReach changed ones it goes on by their place,
// or from the end where there is another number of them.
func keptInOrder(before, after []*Node, same func(was, now *Node) bool) (was, now []bool) {
	was, now = make([]bool, len(before)), make([]bool, len(after))
	old, next := 0, 0
	for old < len(before) && next < len(after) {
		skippedOld, skippedNext, found := nextKept(before[old:], after[next:], same)
		if !found {
			break
		}
		old, next = old+skippedOld+1, next+skippedNext+1
		was[old-1], now[next-1] = true, true
	}
	left, stays := before[old:], after[next:]
	if len(left) == len(stays) {
		for place := range left {
			kept := same(left[place], stays[place])
			was[old+place], now[next+place] = kept, kept
		}
		return was, now
	}
	for end := 1; end <= min(len(left), len(stays)) && same(left[len(left)-end], stays[len(stays)-end]); end++ {
		was[len(was)-end], now[len(now)-end] = true, true
	}
	return was, now
}

func nextKept(before, after []*Node, same func(was, now *Node) bool) (skippedOld, skippedNext int, found bool) {
	for distance := range keptReach + 1 {
		for old := max(0, distance-len(after)+1); old <= min(distance, len(before)-1); old++ {
			if same(before[old], after[distance-old]) {
				return old, distance - old, true
			}
		}
	}
	return 0, 0, false
}
