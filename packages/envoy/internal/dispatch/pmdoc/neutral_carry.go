package pmdoc

import (
	"maps"
	"slices"
)

// NeutralCarry applies to tree the four document-independent approval carry cases that opts
// selects, in their order, copying only the paths they change, and reports whether any changed
// the tree. It is the whole-tree answer that Layout.CarryStream composes from recorded writings.
func NeutralCarry(tree *Node, opts CarryOptions) (*Node, bool) {
	took := false
	apply := func(next *Node, changed bool) { tree = next; took = took || changed }
	if opts.Mask&CarryAnswer != 0 {
		apply(CutCarryBlocks(tree, func(n *Node) bool { return TypeWaitsOnPerson(n.Type) && opts.ApproverAnswered[n.ID()] }, true))
	}
	if opts.Mask&CarryReading != 0 {
		apply(WithoutCarryReadings(tree, opts.Answered))
	}
	if opts.Mask&CarryAttributes != 0 {
		apply(WithoutCarryAskAttributes(tree))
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

func holdsServerAttributes(node *Node) bool {
	for _, name := range ServerAttributes(node.Type) {
		if _, held := node.Attrs.Block[name]; held {
			return true
		}
	}
	return false
}

func withoutServerAttributes(node *Node) (*Node, bool) {
	if !holdsServerAttributes(node) {
		return node, false
	}
	attrs := maps.Clone(node.Attrs.Block)
	for _, name := range ServerAttributes(node.Type) {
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
	view := CheckOf(&copied)
	if gained&CheckSubjectMark != 0 {
		view.ClearSubject()
	}
	if gained&CheckProgramMark != 0 {
		view.ClearProgram()
	}
	return &copied
}

// WithoutCarryAskAttributes takes off each ask block's server-owned attributes
// (ServerAttributes), and reports whether it took any off.
func WithoutCarryAskAttributes(tree *Node) (*Node, bool) {
	return changeCarryBlocks(tree, func(node *Node) (*Node, bool) {
		if !TypeWaitsOnPerson(node.Type) {
			return node, false
		}
		return withoutServerAttributes(node)
	})
}

// WithoutCarryCheckMarks takes off each mark of a check block that the approved check block of
// the same id lacked (CarryOptions.ApprovedMarks), and reports whether it took any off. A block
// whose id approved does not hold keeps every mark, as does each mark its approved block held.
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

// WithoutCarryReadings takes off the readings that a decision, or an ask that answered names,
// closes with (TypedContent), and reports whether it took any off.
func WithoutCarryReadings(tree *Node, answered map[string]bool) (*Node, bool) {
	return changeCarryBlocks(tree, func(node *Node) (*Node, bool) {
		if node.Type != "decision" && (!TypeWaitsOnPerson(node.Type) || !answered[node.ID()]) {
			return node, false
		}
		content, readings := splitAdmitted(node.Type, node.Children)
		if len(readings) == 0 {
			return node, false
		}
		copied := *node
		copied.Children = slices.Clip(content)
		return &copied, true
	})
}

// CutCarryBlocks drops the descendants of tree that drop selects, copying only the paths it
// changes, and reports whether it dropped any. fill gives a container it empties the empty
// paragraph that both readers read an empty container as holding.
func CutCarryBlocks(tree *Node, drop func(*Node) bool, fill bool) (*Node, bool) {
	if tree.Type == "text" || len(tree.Children) == 0 {
		return tree, false
	}
	var children []*Node
	took := false
	for index, child := range tree.Children {
		if drop(child) {
			if children == nil {
				children = make([]*Node, index, len(tree.Children))
				copy(children, tree.Children[:index])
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

// CheckMarks is which of a check block's two marks it holds, a bit for each: subject names what
// the check reads, and program names the program that reads it.
type CheckMarks uint8

const (
	CheckSubjectMark CheckMarks = 1 << iota
	CheckProgramMark
)

// CheckMarksOf reads which marks node, a check block, holds: a mark is held where the block holds
// the attribute as a string, whatever its value, an empty program included. A mark held as null
// is none, as the renderer writes no null mark.
func CheckMarksOf(node *Node) CheckMarks {
	view := CheckOf(node)
	var marks CheckMarks
	if _, held := view.Subject(); held {
		marks |= CheckSubjectMark
	}
	if _, held := view.Program(); held {
		marks |= CheckProgramMark
	}
	return marks
}
