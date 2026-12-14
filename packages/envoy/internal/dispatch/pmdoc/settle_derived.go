package pmdoc

import "slices"

// SettleDerived gives changed lists their read-back spreads and changed table cells
// their column's alignment before an edit's stored text is judged. A task item whose first
// paragraph the edit emptied keeps its box: it is written with an empty comment in that paragraph
// (withEmptyTaskComments), which reads back as the task.
// An unchanged identified block keeps a derived value its prior text already misread, and so does
// an unchanged item (heldDerived.unchanged).
// Both input trees remain unchanged. readBack is the read-back of a document-level block
// that the batch's checks already made (docs' blockReadBacks), taken rather than rendering
// and parsing the block again; nil reads each block back here (ReadBackBlock).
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
		if len(settled) == 0 {
			continue
		}
		if out == doc {
			out = &Node{Type: doc.Type, Attrs: doc.Attrs, Children: slices.Clone(doc.Children)}
		}
		out.Children[index] = withDerived(block, settled)
	}
	return out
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

// blocksByID is blocks by block id, those with none left out.
func blocksByID(blocks []*Node) map[string]*Node {
	byID := make(map[string]*Node, len(blocks))
	for _, block := range blocks {
		if id := block.ID(); id != "" {
			byID[id] = block
		}
	}
	return byID
}

// withDerived is a copy of node whose nodes in settled take their read-back's derived attribute.
func withDerived(node *Node, settled map[*Node]*Node) *Node {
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
	if len(node.Children) > 0 {
		out.Children = make([]*Node, len(node.Children))
		for index, child := range node.Children {
			out.Children[index] = withDerived(child, settled)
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

// unchanged reports whether before holds a list, list item or table header or body cell of node's
// id Equal to node (derivedByID); it reports false for any other node.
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

// blockDerivedDifferences pairs blocks with derived attributes left aside.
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
