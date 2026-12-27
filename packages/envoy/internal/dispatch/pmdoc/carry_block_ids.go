package pmdoc

import "slices"

func carryBlockIDs(next, live *Node) {
	active.Load().carryBlockIDs(next, live)
}

func (m *compiledManifest) carryBlockIDs(next, live *Node) {
	if next == nil || live == nil {
		return
	}
	carrier := blockIDCarrier{manifest: m, named: blockIDCounts(next)}
	carrier.carryChildren(next.Children, StripAnchorMarks(live).Children)
}

type blockIDCarrier struct {
	manifest *compiledManifest
	named    map[string]int
}

func (c blockIDCarrier) carryChildren(next, live []*Node) {
	nextChildren := appendPNodeContent(nil, next)
	liveChildren := appendPNodeContent(nil, live)
	left, right := c.manifest.unchangedEnds(nextChildren, liveChildren)
	for index := range left {
		c.carryUnchangedChild(nextChildren[index], liveChildren[index])
	}
	for index := 1; index <= right; index++ {
		c.carryUnchangedChild(nextChildren[len(nextChildren)-index], liveChildren[len(liveChildren)-index])
	}

	leftAt, rightAt := -1, -1
	var leftFactor, rightFactor int
	for len(liveChildren)-left-right > 0 && len(nextChildren)-left-right > 0 {
		leftLive, leftNext := liveChildren[left], nextChildren[left]
		rightLive, rightNext := liveChildren[len(liveChildren)-right-1], nextChildren[len(nextChildren)-right-1]
		if leftLive.isText() && leftNext.isText() {
			left++
			continue
		}

		leftMatches := !leftLive.isText() && sameChildKind(leftNext, leftLive)
		rightMatches := !rightLive.isText() && sameChildKind(rightNext, rightLive)
		if leftMatches && rightMatches {
			if leftAt != left {
				leftFactor, leftAt = c.manifest.childEqualityFactor(leftNext.element, leftLive.element), left
			}
			if rightAt != right {
				rightFactor, rightAt = c.manifest.childEqualityFactor(rightNext.element, rightLive.element), right
			}
			if leftFactor < rightFactor {
				leftMatches = false
			} else {
				rightMatches = false
			}
		}

		switch {
		case leftMatches:
			c.carryKept(leftNext.element, leftLive.element)
			left++
		case rightMatches:
			c.carryKept(rightNext.element, rightLive.element)
			right++
		default:
			run := 1
			for left+run < len(liveChildren)-right && left+run < len(nextChildren)-right && !sameChildKind(nextChildren[left+run], liveChildren[left+run]) {
				run++
			}
			left += run
		}
	}
}

func (c blockIDCarrier) carryKept(next, live *Node) {
	if c.manifest.unchangedNode(next, live) {
		c.carryUnchanged(next, live)
		return
	}
	if _, typed := c.manifest.typedBlock(next.Type); typed {
		nextID, named := storedBlockID(next)
		if liveID, _ := storedBlockID(live); !named || nextID != liveID {
			return
		}
	} else if isUntypedContainer(next.Type) {
		c.carryID(next, live)
	}
	c.carryChildren(next.Children, live.Children)
}

func isUntypedContainer(nodeType string) bool {
	switch nodeType {
	case "bullet_list", "ordered_list", "list_item", "blockquote", "footnote_definition",
		"table", "table_header_row", "table_row", "table_header", "table_cell":
		return true
	}
	return false
}

func (c blockIDCarrier) carryUnchangedChild(next, live normalizedChild) {
	if !next.isText() {
		c.carryUnchanged(next.element, live.element)
	}
}

func (c blockIDCarrier) carryUnchanged(next, live *Node) {
	if next.Type == "text" {
		return
	}
	c.carryID(next, live)
	for index, child := range next.Children {
		c.carryUnchanged(child, live.Children[index])
	}
}

func (c blockIDCarrier) carryID(next, live *Node) {
	if next.Type == "doc" || isInlineNodeType(next.Type) {
		return
	}
	if _, has := storedBlockID(next); has {
		return
	}
	id, storable := storedBlockID(live)
	if !storable || c.named[id] > 0 {
		return
	}
	next.Attrs = next.Attrs.withID(id)
}

func childEqualityFactor(next, live *Node) int {
	return active.Load().childEqualityFactor(next, live)
}

func (m *compiledManifest) childEqualityFactor(next, live *Node) int {
	left, right := m.unchangedEnds(appendPNodeContent(nil, next.Children), appendPNodeContent(nil, live.Children))
	return left + right
}

func unchangedEnds(next, live []normalizedChild) (left, right int) {
	return active.Load().unchangedEnds(next, live)
}

func (m *compiledManifest) unchangedEnds(next, live []normalizedChild) (left, right int) {
	limit := min(len(live), len(next))
	for left < limit && m.unchangedChild(next[left], live[left]) {
		left++
	}
	for left+right < limit && m.unchangedChild(next[len(next)-right-1], live[len(live)-right-1]) {
		right++
	}
	return left, right
}

func sameChildKind(next, live normalizedChild) bool {
	if next.isText() || live.isText() {
		return next.isText() && live.isText()
	}
	return next.element.Type == live.element.Type
}

func unchangedChild(next, live normalizedChild) bool {
	return active.Load().unchangedChild(next, live)
}

func (m *compiledManifest) unchangedChild(next, live normalizedChild) bool {
	if next.isText() != live.isText() {
		return false
	}
	if !next.isText() {
		return m.unchangedNode(next.element, live.element)
	}
	return slices.EqualFunc(next.text, live.text, m.unchangedNode)
}

func unchangedNode(next, live *Node) bool {
	return active.Load().unchangedNode(next, live)
}

func (m *compiledManifest) unchangedNode(next, live *Node) bool {
	return equalNode(next, live, m.unchangedAttrs)
}

func unchangedAttrs(next, live *Node) bool {
	return active.Load().unchangedAttrs(next, live)
}

func (m *compiledManifest) unchangedAttrs(next, live *Node) bool {
	typ, typed := m.typedBlock(next.Type)
	if !typed {
		return attrsEqualButBlockID(next.Attrs, live.Attrs)
	}
	return attrsEqualButServerState(next.Attrs, live.Attrs, typ.Attributes, next.ID() == "")
}
