package pmdoc

import "slices"

// SettleDerived asks readBack, which nil makes ReadBackBlock, for blocks of before and of doc. A
// readBack may answer from the changed rows of a table only for the tables of TablePairs.
func SettleDerived(before, doc *Node, readBack func(*Node) BlockReadBack) *Node {
	if readBack == nil {
		readBack = ReadBackBlock
	}
	tops := blocksByID(before.Children)
	var held *heldDerived
	heldBefore := func() *heldDerived {
		if held == nil {
			held = newHeldDerived(before, readBack)
		}
		return held
	}
	out := doc
	for index, block := range doc.Children {
		if !holdsDerived(block) {
			continue
		}
		if previous := tops[block.ID()]; previous == block || previous.Equal(block) {
			continue
		}
		var settled map[*Node]*Node
		if back := readBack(block).Block; back != nil {
			blockDerivedDifferences(block, back, func(node, read *Node, _ string) {
				if heldBefore().kept(node) {
					return
				}
				if settled == nil {
					settled = map[*Node]*Node{}
				}
				settled[node] = read
			})
		}
		var emptied map[*Node]bool
		Walk(block, func(node *Node) bool {
			if emptiedTask(node) && !heldBefore().unchanged(node) {
				if emptied == nil {
					emptied = map[*Node]bool{}
				}
				emptied[node] = true
			}
			return true
		})
		if len(settled) == 0 && len(emptied) == 0 {
			continue
		}
		if out == doc {
			out = &Node{Type: doc.Type, Attrs: doc.Attrs, Children: slices.Clone(doc.Children)}
		}
		out.Children[index] = withDerived(block, settled, emptied)
	}
	return out
}

// TablePair is one top-level table before and after an edit.
type TablePair struct{ Before, After *Node }

// TablePairs is the changed top-level tables for which SettleDerived may be given the answers of
// ReadBackBlockPair. SettleDerived finds what a cell was by the id of the cell, over the whole
// document, and the last cell of that id counts. An answer from the changed rows says nothing of the
// other rows, so a table is left out where a cell of it had no id before the edit, or shares its id
// with another block of its document. A table is left out too where another one has its id.
//
// A caller that knows BlockIDRepairCount of before to be 0 says so with distinct. Only an id of what
// changed can then name two blocks.
func TablePairs(before, after *Node, distinct bool) []TablePair {
	was, now := tablesByID(before), tablesByID(after)
	var pairs []TablePair
	for _, block := range after.Children {
		if previous := was[block.ID()]; previous != nil && previous != block && now[block.ID()] == block {
			pairs = append(pairs, TablePair{Before: previous, After: block})
		}
	}
	if len(pairs) == 0 {
		return nil
	}
	var ambiguousBefore, ambiguousAfter map[string]bool
	if distinct {
		ambiguousAfter = repeatedChangedIDs(before, after)
	} else {
		ambiguousBefore, ambiguousAfter = repeatedIDs(before), repeatedIDs(after)
		ambiguousBefore[""] = true
	}
	return slices.DeleteFunc(pairs, func(pair TablePair) bool {
		return holdsCellNamed(pair.Before, ambiguousBefore) || holdsCellNamed(pair.After, ambiguousAfter)
	})
}

func tablesByID(doc *Node) map[string]*Node {
	return blocksNamedOnce(doc, func(block *Node) bool { return block.Type == "table" })
}

func blocksNamedOnce(doc *Node, wanted func(*Node) bool) map[string]*Node {
	blocks := map[string]*Node{}
	for _, block := range doc.Children {
		id := block.ID()
		if id == "" || !wanted(block) {
			continue
		}
		if _, repeated := blocks[id]; repeated {
			block = nil
		}
		blocks[id] = block
	}
	return blocks
}

func repeatedIDs(doc *Node) map[string]bool {
	repeated := map[string]bool{}
	Walk(doc, func(node *Node) bool {
		if id := node.ID(); id != "" {
			_, seen := repeated[id]
			repeated[id] = seen
		}
		return true
	})
	return repeated
}

func repeatedChangedIDs(before, after *Node) map[string]bool {
	times := map[string]int{}
	changedIDs(before.Children, after.Children, times)
	Walk(after, func(node *Node) bool {
		if id := node.ID(); id != "" {
			if seen, changed := times[id]; changed {
				times[id] = seen + 1
			}
		}
		return true
	})
	repeated := map[string]bool{}
	for id, seen := range times {
		if seen > 1 {
			repeated[id] = true
		}
	}
	return repeated
}

func changedIDs(before, after []*Node, ids map[string]int) {
	first, end := ChangedBlocks(before, after)
	for index := first; index < end; index++ {
		block := after[index]
		if len(before) == len(after) && before[index].ID() == block.ID() {
			if before[index] != block {
				ids[block.ID()] = 0
				changedIDs(before[index].Children, block.Children, ids)
			}
			continue
		}
		Walk(block, func(node *Node) bool {
			ids[node.ID()] = 0
			return true
		})
	}
}

func holdsCellNamed(table *Node, ids map[string]bool) bool {
	return slices.ContainsFunc(table.Children, func(row *Node) bool {
		return slices.ContainsFunc(row.Children, func(cell *Node) bool { return ids[cell.ID()] })
	})
}

func emptiedTask(node *Node) bool {
	if node.Type != "list_item" || !opensWithUnwrittenParagraph(node) {
		return false
	}
	_, task := attrsOf[ListItemAttrs](node.Attrs.Core).Checked.Get()
	return task
}

func derivedAttribute(nodeType string) string {
	switch nodeType {
	case "bullet_list", "ordered_list", "list_item":
		return "spread"
	case "table_header", "table_cell":
		return "alignment"
	}
	return ""
}

func derivedValue(node *Node, name string) any {
	if name == "alignment" {
		switch alignment := attrsOf[TableCellAttrs](node.Attrs.Core).Alignment.Value(); alignment {
		case "left", "center", "right":
			return alignment
		}
		return ""
	}
	if spread, held := listSpread(node).Get(); held {
		return spread
	}
	return nil
}

func holdsDerived(block *Node) bool {
	found := false
	Walk(block, func(node *Node) bool {
		found = isList(node) || node.Type == "table"
		return !found
	})
	return found
}

func blocksByID(blocks []*Node) map[string]*Node {
	byID := make(map[string]*Node, len(blocks))
	for _, block := range blocks {
		if id := block.ID(); id != "" {
			byID[id] = block
		}
	}
	return byID
}

func withDerived(node *Node, settled map[*Node]*Node, emptied map[*Node]bool) *Node {
	out := &Node{Type: node.Type, Attrs: cloneAttrs(node.Attrs), Text: node.Text, Marks: cloneMarks(node.Marks)}
	if read, ok := settled[node]; ok {
		switch derivedAttribute(node.Type) {
		case "spread":
			setListSpread(out, listSpread(read))
		case "alignment":
			cell := attrsOf[TableCellAttrs](out.Attrs.Core)
			cell.Alignment = attrsOf[TableCellAttrs](read.Attrs.Core).Alignment
			out.Attrs.Core = cell
			out.Attrs = out.Attrs.withoutCarried("alignment")
		}
	}
	if emptied[node] {
		out.Attrs = out.Attrs.WithoutTaskChecked()
	}
	if len(node.Children) > 0 {
		out.Children = make([]*Node, len(node.Children))
		for index, child := range node.Children {
			out.Children[index] = withDerived(child, settled, emptied)
		}
	}
	return out
}

type heldDerived struct {
	derived, blocks map[string]*Node
	stale           map[*Node]map[string]bool
	readBack        func(*Node) BlockReadBack
}

func newHeldDerived(before *Node, readBack func(*Node) BlockReadBack) *heldDerived {
	held := &heldDerived{derived: map[string]*Node{}, blocks: map[string]*Node{}, stale: map[*Node]map[string]bool{}, readBack: readBack}
	for _, block := range before.Children {
		for id, node := range derivedByID(block) {
			held.derived[id], held.blocks[id] = node, block
		}
	}
	return held
}

func (held *heldDerived) kept(node *Node) bool {
	if !held.unchanged(node) {
		return false
	}
	id := node.ID()
	block := held.blocks[id]
	stale, read := held.stale[block]
	if !read {
		stale = staleBlockDerived(block, held.readBack)
		held.stale[block] = stale
	}
	return stale == nil || stale[id]
}

func (held *heldDerived) unchanged(node *Node) bool {
	previous, ok := held.derived[node.ID()]
	return ok && previous.Equal(node)
}

func staleBlockDerived(block *Node, readBack func(*Node) BlockReadBack) map[string]bool {
	back := readBack(block).Block
	if back == nil {
		return nil
	}
	stale := map[string]bool{}
	blockDerivedDifferences(block, back, func(node, _ *Node, _ string) {
		stale[node.ID()] = true
	})
	return stale
}

func derivedByID(tree *Node) map[string]*Node {
	derived := map[string]*Node{}
	Walk(tree, func(node *Node) bool {
		if id := node.ID(); id != "" && derivedAttribute(node.Type) != "" {
			derived[id] = node
		}
		return true
	})
	return derived
}

func blockDerivedDifferences(node, back *Node, visit func(node, read *Node, name string)) {
	if node.Type != back.Type || isTextblock(node.Type) {
		return
	}
	if name := derivedAttribute(node.Type); name != "" && derivedValue(node, name) != derivedValue(back, name) {
		visit(node, back, name)
	}
	written := writtenChildren(node)
	pairs, _ := pairChildren(node.Type, written, back.Children, derivedAside)
	for _, pair := range pairs {
		blockDerivedDifferences(written[pair[0]], back.Children[pair[1]], visit)
	}
}

var derivedAside = skip{names: map[string]bool{"spread": true, "alignment": true}}
