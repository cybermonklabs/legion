package pmdoc

import "slices"

type unitReads struct {
	sizes      map[*Node]int
	texts      [2]map[*Node]blockText
	ids        map[*Node][]string
	idSearches int
}

func (d ValidDocument) unitReads() *unitReads {
	if d.parts == nil {
		return &unitReads{}
	}
	return d.parts.units
}

func holdsUnits(node *Node) bool {
	return node.Type == "table" || isList(node) || typeHoldsBlocks(node.Type)
}

func keptRead[V any](reads *map[*Node]V, node *Node, read func(*Node) V) V {
	value, held := (*reads)[node]
	if !held {
		value = read(node)
		if *reads == nil {
			*reads = map[*Node]V{}
		}
		(*reads)[node] = value
	}
	return value
}

func (u *unitReads) size(node *Node) int { return keptRead(&u.sizes, node, u.measure) }

func (u *unitReads) measure(node *Node) int {
	if !holdsUnits(node) {
		return nodeSize(node)
	}
	countTreeWork(1)
	size := boundaryTokens(node.Type)
	for _, child := range node.Children {
		size += u.size(child)
	}
	return size
}

func (u *unitReads) childSize(parent *Node) func(*Node) int {
	if holdsUnits(parent) {
		return u.size
	}
	return nodeSize
}

func (u *unitReads) walkNear(node *Node, path []int, pos int, r Range, visit func(n *Node, path []int, pos, end int) bool) bool {
	if !holdsUnits(node) {
		return walkFrom(node, path, pos, visit)
	}
	countTreeWork(1)
	if !visit(node, path, pos, pos+u.size(node)) {
		return false
	}
	pos += boundaryTokens(node.Type) / 2
	for index, child := range node.Children {
		if pos > r.To {
			break
		}
		end := pos + u.size(child)
		if end >= r.From && !u.walkNear(child, append(path, index), pos, r, visit) {
			return false
		}
		pos = end
	}
	return true
}

func (u *unitReads) textblockHolds(node *Node, pos int, r Range) bool {
	if isTextblock(node.Type) {
		return pos < r.From && r.To < pos+nodeSize(node)
	}
	size := u.childSize(node)
	pos += boundaryTokens(node.Type) / 2
	for _, child := range node.Children {
		end := pos + size(child)
		if r.From < end {
			return u.textblockHolds(child, pos, r)
		}
		pos = end
	}
	return false
}

func (u *unitReads) searchIDs() {
	if u.idSearches++; u.idSearches > searchesOfTheNodes && u.ids == nil {
		u.ids = map[*Node][]string{}
	}
}

func (u *unitReads) holdsBlock(node *Node, blockID string) bool {
	switch {
	case holdsUnits(node):
		id, named := node.Attrs.BlockID.Get()
		return named && id == blockID || slices.ContainsFunc(node.Children, func(child *Node) bool { return u.holdsBlock(child, blockID) })
	case u.ids == nil:
		held := false
		Walk(node, func(node *Node) bool {
			id, named := node.Attrs.BlockID.Get()
			held = named && id == blockID && !isInlineNodeType(node.Type)
			return !held
		})
		return held
	}
	return slices.Contains(keptRead(&u.ids, node, heldBlockIDs), blockID)
}

func (u *unitReads) eachBlockID(node *Node, visit func(id string)) {
	if holdsUnits(node) {
		if id, named := node.Attrs.BlockID.Get(); named {
			visit(id)
		}
		for _, child := range node.Children {
			u.eachBlockID(child, visit)
		}
		return
	}
	ids := heldBlockIDs
	if u.ids != nil {
		ids = func(node *Node) []string { return keptRead(&u.ids, node, heldBlockIDs) }
	}
	for _, id := range ids(node) {
		visit(id)
	}
}

func (u *unitReads) findBlock(node *Node, path []int, pos int, blockID string) ([]int, Range, bool) {
	if !holdsUnits(node) {
		return findBlockFrom(node, path, pos, blockID)
	}
	if id, named := node.Attrs.BlockID.Get(); named && id == blockID {
		return slices.Clone(path), Range{From: pos, To: pos + u.size(node)}, true
	}
	pos += boundaryTokens(node.Type) / 2
	for index, child := range node.Children {
		if u.holdsBlock(child, blockID) {
			return u.findBlock(child, append(path, index), pos, blockID)
		}
		pos += u.size(child)
	}
	return nil, Range{}, false
}

func heldBlockIDs(block *Node) []string {
	var ids []string
	Walk(block, func(node *Node) bool {
		if id, held := node.Attrs.BlockID.Get(); held && !isInlineNodeType(node.Type) {
			ids = append(ids, id)
		}
		return true
	})
	return ids
}

// unitText is the text of a unit, which stands at the offset at in its block. list is the list that the
// unit is an item of.
type unitText struct {
	unit  *Node
	list  *Node
	at    int
	value string
}

func (u *unitReads) textsIn(form textForm) func(block *Node) []unitText {
	return func(block *Node) []unitText {
		var texts []unitText
		var read func(node, list *Node, at int)
		read = func(node, list *Node, at int) {
			if !holdsUnits(node) {
				var text blockText
				if node == block {
					text = form.read(node)
				} else {
					text = keptRead(&u.texts[form], node, form.read)
				}
				if text.held {
					texts = append(texts, unitText{unit: node, list: list, at: at, value: text.value})
				}
				return
			}
			at += boundaryTokens(node.Type) / 2
			list = nil
			if isList(node) {
				list = node
			}
			for _, child := range node.Children {
				read(child, list, at)
				at += u.size(child)
			}
		}
		read(block, nil, 0)
		return texts
	}
}
