package pmdoc

import (
	"maps"
	"slices"
)

// NeutralCarry applies the same four pure transforms used by the whole-tree carry oracle.
func NeutralCarry(tree *Node, opts CarryOptions) (*Node, bool) {
	return active.Load().neutralCarry(tree, opts)
}

func (m *compiledManifest) neutralCarry(tree *Node, opts CarryOptions) (*Node, bool) {
	took := false
	apply := func(next *Node, changed bool) { tree = next; took = took || changed }
	if opts.Mask&CarryAnswer != 0 {
		apply(CutCarryBlocks(tree, func(n *Node) bool { return m.waitingTypes[n.Type] && opts.ApproverAnswered[n.ID()] }, true))
	}
	if opts.Mask&CarryReading != 0 {
		apply(m.withoutCarryReadings(tree, opts.Answered))
	}
	if opts.Mask&CarryAttributes != 0 {
		apply(m.withoutCarryAskAttributes(tree))
	}
	if opts.Mask&CarryCheckMarks != 0 && opts.Version {
		apply(WithoutCarryCheckMarks(tree, opts.ApprovedMarks))
	}
	return tree, took
}

func changeCarryBlocks(tree *Node, change func(*Node) (*Node, bool)) (*Node, bool) {
	node, changed := change(tree)
	var children []*Node
	if tree.Type != "text" {
		for index, child := range node.Children {
			next, took := changeCarryBlocks(child, change)
			if !took {
				continue
			}
			if children == nil {
				children = slices.Clone(node.Children)
			}
			children[index] = next
		}
	}
	if children == nil {
		return node, changed
	}
	if !changed {
		copied := *node
		node = &copied
	}
	node.Children = children
	return node, true
}

// holdsServerAttributes reports whether ask node holds one of the server-owned attributes its
// schema declares (ServerAttributes).
func holdsServerAttributes(node *Node) bool {
	return active.Load().holdsServerAttributes(node)
}

func (m *compiledManifest) holdsServerAttributes(node *Node) bool {
	for _, name := range m.serverAttributes[node.Type] {
		if _, held := node.Attrs.Block[name]; held {
			return true
		}
	}
	return false
}

// withoutServerAttributes is ask node without the server-owned attributes it holds, a copy, and
// whether it held any; node itself where it held none.
func withoutServerAttributes(node *Node) (*Node, bool) {
	return active.Load().withoutServerAttributes(node)
}

func (m *compiledManifest) withoutServerAttributes(node *Node) (*Node, bool) {
	if !m.holdsServerAttributes(node) {
		return node, false
	}
	attrs := maps.Clone(node.Attrs.Block)
	for _, name := range m.serverAttributes[node.Type] {
		delete(attrs, name)
	}
	copied := *node
	copied.Attrs.Block = attrs
	return &copied, true
}

// WithoutGainedCheckMarks is check node, a copy, without the marks gained names.
func WithoutGainedCheckMarks(node *Node, gained CheckMarks) *Node {
	copied := *node
	copied.Attrs.Block = maps.Clone(node.Attrs.Block)
	withoutCheckMarks(CheckOf(&copied), gained)
	return &copied
}

// WithoutCarryAskAttributes removes the server-owned attributes declared by each ask's schema.
func WithoutCarryAskAttributes(tree *Node) (*Node, bool) {
	return active.Load().withoutCarryAskAttributes(tree)
}

func (m *compiledManifest) withoutCarryAskAttributes(tree *Node) (*Node, bool) {
	return changeCarryBlocks(tree, func(node *Node) (*Node, bool) {
		if !m.waitingTypes[node.Type] {
			return node, false
		}
		return m.withoutServerAttributes(node)
	})
}

// WithoutCarryCheckMarks takes off each mark of a check block that the approved check block of
// the same id lacked (CarryOptions.ApprovedMarks), and whether it took any off. A block whose id
// approved does not hold keeps every mark, as does each mark its approved block held.
func WithoutCarryCheckMarks(tree *Node, approved map[string]CheckMarks) (*Node, bool) {
	if len(approved) == 0 {
		return tree, false
	}
	return changeCarryBlocks(tree, func(node *Node) (*Node, bool) {
		if node.Type != "check" {
			return node, false
		}
		earlier, held := approved[node.ID()]
		if !held {
			return node, false
		}
		gained := CheckMarksOf(node) &^ earlier
		if gained == 0 {
			return node, false
		}
		return WithoutGainedCheckMarks(node, gained), true
	})
}

// WithoutCarryReadings strips trailing admitted readings of decisions and answered asks.
func WithoutCarryReadings(tree *Node, answered map[string]bool) (*Node, bool) {
	return active.Load().withoutCarryReadings(tree, answered)
}

func (m *compiledManifest) withoutCarryReadings(tree *Node, answered map[string]bool) (*Node, bool) {
	return changeCarryBlocks(tree, func(node *Node) (*Node, bool) {
		if node.Type != "decision" && (!m.waitingTypes[node.Type] || !answered[node.ID()]) {
			return node, false
		}
		content, readings := m.splitAdmitted(node.Type, node.Children)
		if len(readings) == 0 {
			return node, false
		}
		copied := *node
		copied.Children = slices.Clip(content)
		return &copied, true
	})
}

// CutCarryBlocks drops selected descendants, copying only changed paths. fill gives an emptied
// container the paragraph both readers supply, so the resulting tree remains renderable.
func CutCarryBlocks(tree *Node, drop func(*Node) bool, fill bool) (*Node, bool) {
	if tree.Type == "text" || len(tree.Children) == 0 {
		return tree, false
	}
	var children []*Node
	took := false
	for index, child := range tree.Children {
		if drop(child) {
			if children == nil {
				children = slices.Clone(tree.Children[:index])
				if children == nil {
					children = make([]*Node, 0, len(tree.Children))
				}
			}
			took = true
			continue
		}
		next, below := CutCarryBlocks(child, drop, fill)
		if below && children == nil {
			children = make([]*Node, index, len(tree.Children))
			copy(children, tree.Children[:index])
		}
		if children != nil {
			children = append(children, next)
		}
		took = took || below
	}
	if !took {
		return tree, false
	}
	if fill && len(children) == 0 {
		children = []*Node{{Type: "paragraph"}}
	}
	copied := *tree
	copied.Children = children
	return &copied, true
}
