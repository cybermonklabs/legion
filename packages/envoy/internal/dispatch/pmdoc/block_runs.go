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
// inserted, and as few blocks as possible count as moved. A block without an id matches none, and
// of the blocks that share an id only the first can match.
func (d *RenderedDocument) RunsTo(after *Node) []BlockRun {
	partners := partnersOf(d.Tree.Children, after.Children)
	var runs []BlockRun
	next := 0
	for old, block := range d.Tree.Children {
		partner := partners[old]
		if partner < 0 {
			runs = AppendBlockRun(runs, BlockDeleted, 1)
			continue
		}
		if partner > next {
			runs = AppendBlockRun(runs, BlockInserted, partner-next)
		}
		edit := BlockChanged
		if block.EqualWithBlockIDs(after.Children[partner]) {
			edit = BlockKept
		}
		runs = AppendBlockRun(runs, edit, 1)
		next = partner + 1
	}
	if next < len(after.Children) {
		runs = AppendBlockRun(runs, BlockInserted, len(after.Children)-next)
	}
	return runs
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
