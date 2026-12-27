package pmdoc

import "slices"

func SettleDerived(before, doc *Node, readBack func(*Node) BlockReadBack) *Node {
	return CurrentSchemaContext().manifest.settleDerived(before, doc, readBack)
}

// SettleDerived settles the changed blocks' derived values under this captured context. A block of
// doc no edit read is one no operation changed, and is left as it stands.
func (c SchemaContext) SettleDerived(before, doc *SparseDocument, readBack func(*Node) BlockReadBack) *SparseDocument {
	return sparseDocument(c.manifest.settleDerived(before.node(), doc.node(), readBack))
}

func (m *compiledManifest) settleDerived(before, doc *Node, readBack func(*Node) BlockReadBack) *Node {
	if readBack == nil {
		readBack = m.readBackBlockAlone
	}
	var tops map[string]*Node
	var held *heldDerived
	heldBefore := func() *heldDerived {
		if held == nil {
			held = m.newHeldDerived(before, readBack)
		}
		return held
	}
	out := doc
	for index, block := range doc.Children {
		if !holdsDerived(block) {
			continue
		}
		if tops == nil {
			tops = blocksByID(before.Children)
		}
		if previous := tops[block.ID()]; previous == block || previous.Equal(block) {
			continue
		}
		var settled map[*Node]*Node
		if back := readBack(block).Block; back != nil {
			m.blockDerivedDifferences(block, back, func(node, read *Node, _ string) {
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
	held := 0
	for _, block := range blocks {
		if block.ID() != "" {
			held++
		}
	}
	byID := make(map[string]*Node, held)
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
	manifest        *compiledManifest
	derived, blocks map[string]*Node
	stale           map[*Node]map[string]bool
	readBack        func(*Node) BlockReadBack
}

func (m *compiledManifest) newHeldDerived(before *Node, readBack func(*Node) BlockReadBack) *heldDerived {
	held := &heldDerived{manifest: m, derived: map[string]*Node{}, blocks: map[string]*Node{}, stale: map[*Node]map[string]bool{}, readBack: readBack}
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
		stale = held.manifest.staleBlockDerived(block, held.readBack)
		held.stale[block] = stale
	}
	return stale == nil || stale[id]
}

func (held *heldDerived) unchanged(node *Node) bool {
	previous, ok := held.derived[node.ID()]
	return ok && previous.Equal(node)
}

func (m *compiledManifest) staleBlockDerived(block *Node, readBack func(*Node) BlockReadBack) map[string]bool {
	back := readBack(block).Block
	if back == nil {
		return nil
	}
	stale := map[string]bool{}
	m.blockDerivedDifferences(block, back, func(node, _ *Node, _ string) {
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
	active.Load().blockDerivedDifferences(node, back, visit)
}

func (m *compiledManifest) blockDerivedDifferences(node, back *Node, visit func(node, read *Node, name string)) {
	if node.Type != back.Type || isTextblock(node.Type) {
		return
	}
	if name := derivedAttribute(node.Type); name != "" && derivedValue(node, name) != derivedValue(back, name) {
		visit(node, back, name)
	}
	written := m.writtenChildren(node)
	pairs, _ := m.pairChildren(node.Type, written, back.Children, derivedAside)
	for _, pair := range pairs {
		m.blockDerivedDifferences(written[pair[0]], back.Children[pair[1]], visit)
	}
}

var derivedAside = skip{names: map[string]bool{"spread": true, "alignment": true}}
