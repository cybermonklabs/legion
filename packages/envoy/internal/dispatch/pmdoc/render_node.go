package pmdoc

// renderNode is what the container writer reads of a block: a node of the tree the renderer
// writes, or a selection of a carry record that the carry composer writes (carrySelection), which
// holds no node. The renderer's spacing and scope rules read a block through it, so both writers
// follow one rule.
type renderNode interface {
	renderType() string
	renderLen() int
	renderChild(int) renderNode
	renderSpread() bool
	renderOrder() int
	renderHardBreak() bool
	renderLevel() int
}

func (n *Node) renderType() string           { return n.Type }
func (n *Node) renderLen() int               { return len(n.Children) }
func (n *Node) renderChild(i int) renderNode { return n.Children[i] }
func (n *Node) renderSpread() bool           { return listSpread(n).Value() }
func (n *Node) renderOrder() int             { return IntOr(attrsOf[OrderedListAttrs](n.Attrs.Core).Order, 1) }
func (n *Node) renderHardBreak() bool        { return holdsHardBreak(n.Children) }
func (n *Node) renderLevel() int             { return HeadingLevel(n) }

func renderLast(n renderNode) renderNode { return n.renderChild(n.renderLen() - 1) }
func renderEmpty(n renderNode) bool      { return n.renderType() == "paragraph" && n.renderLen() == 0 }

func isList(n renderNode) bool {
	return n.renderType() == "bullet_list" || n.renderType() == "ordered_list"
}

func holdsOnlyAnEmptyParagraph(n renderNode) bool {
	return n.renderLen() == 1 && renderEmpty(n.renderChild(0))
}

func opensWithEmptyParagraph(item renderNode) bool {
	return item.renderLen() > 0 && renderEmpty(item.renderChild(0))
}

func opensWithUnwrittenParagraph(item renderNode) bool {
	return item.renderLen() > 1 && opensWithEmptyParagraph(item)
}

// spreadElsewhere reports whether a blank line between two of container's blocks from from on
// spreads it wherever it stands: one after a block that is neither a list nor a footnote
// definition, whose blank lines after them can be their own.
func spreadElsewhere(container renderNode, from int) bool {
	for i := from + 1; i < container.renderLen(); i++ {
		previous := container.renderChild(i - 1)
		if previous.renderType() != "footnote_definition" && !isList(previous) {
			return true
		}
	}
	return false
}

func itemWritesOnly(item, block renderNode) bool {
	if item == nil || !item.renderSpread() {
		return false
	}
	from := 0
	if opensWithUnwrittenParagraph(item) {
		from = 1
	}
	return item.renderLen()-from == 1 && item.renderChild(from) == block
}

func loosenessReadsSpread(list renderNode) bool {
	anySpread := false
	for i := range list.renderLen() {
		item, written := list.renderChild(i), 0
		for j := range item.renderLen() {
			if !renderEmpty(item.renderChild(j)) {
				written++
			}
		}
		spread := item.renderSpread()
		if spread != (written > 1) {
			return false
		}
		anySpread = anySpread || spread
	}
	return !anySpread || !list.renderSpread()
}
