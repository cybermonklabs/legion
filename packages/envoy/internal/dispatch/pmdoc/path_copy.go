package pmdoc

import "slices"

// The path copy: an operation on a document copies the
// nodes on the path to the node it changes and shares every other node with the document it was
// given, in place of a copy of the whole tree (cloneNode), and validates the top-level blocks it
// changed rather than the whole document. The document it was given is left as it was: every
// node the operation writes to is one of its own copies.

// pathCopy is root copied along path: a new root, a new node for each node on path, and every
// other child of each of them the child root holds, shared by pointer. at is the copy at the end
// of path, which the caller may give other children, other attributes or other text without
// changing root. An empty path copies root alone.
func pathCopy(root *Node, path []int) (out, at *Node) {
	out = shallowCopy(root)
	return out, copiedPath(root, out, path)
}

// copiedPath is the node at the end of path in out, a copy of root, with every node of out on
// path copied: a node this copy made already is taken as it stands, so two paths copied through
// one node share that copy, and the copy at the end of either stays the node out holds.
func copiedPath(root, out *Node, path []int) *Node {
	from, at := root, out
	for _, index := range path {
		if at.Children[index] == from.Children[index] {
			at.Children[index] = shallowCopy(at.Children[index])
		}
		from, at = from.Children[index], at.Children[index]
	}
	return at
}

// shallowCopy is node with attributes, marks and a child slice of its own, holding the same
// children: a copy whose children a caller may replace, add to or remove without changing
// node's. A node with no children keeps none, so a copy prints as the node does (Node.Equal
// compares no slice's identity).
func shallowCopy(node *Node) *Node {
	return copyHolding(node, slices.Clone(node.Children))
}

// copyHolding is shallowCopy of node holding children in place of a copy of node's own: a caller
// that builds the copy's children itself - a prefix or a suffix of node's, or node's around an
// insertion - hands them over rather than first copying every child node holds. children is a
// slice the caller made, never node's own, so the copy's children can change without changing
// node's.
func copyHolding(node *Node, children []*Node) *Node {
	return &Node{
		Type:     node.Type,
		Attrs:    cloneAttrs(node.Attrs),
		Text:     node.Text,
		Marks:    cloneMarks(node.Marks),
		Children: children,
	}
}

// validateChanged is Validate of out, a document a path copy changed at the top-level blocks
// changed, in ascending order: each of those blocks validated where it stands (validateNode at
// depth 1, as Layout.splice validates a block it renders), and then the document's own rule,
// that it holds at least one child and that every child is a block, which reads each child's
// type and nothing under it. Every other block was validated when the document was
// (ValidateDocument), and the change did not touch it.
//
// Where the document's own rule fails, the whole Validate runs and answers: that is the refusal
// path, where the operation is answered with an error rather than stored, and its words are then
// the ones the whole document's Validate gives.
func (m *compiledManifest) validateChanged(out *Node, changed ...int) error {
	for _, index := range changed {
		if index < 0 || index >= len(out.Children) {
			return m.validateNode(out, 0)
		}
		if err := m.validateNode(out.Children[index], 1); err != nil {
			return err
		}
	}
	if m.contentBreak(BlockContentBlocks, out.Children) != "" {
		return m.validateNode(out, 0)
	}
	return nil
}

// validateRemoval is Validate of out, the document a removal at path made from doc, kept being how
// many blocks the removal put in the removed block's place (keptBlocks): the top-level blocks the
// removal changed and the document's own rule. A removal of a top-level block changes the kept
// blocks standing in its place, path[0] onwards, each a top-level block of out now, and no other.
// A removal inside a top-level block changes that block alone and empties at most it, so a
// document with as many blocks as before kept that one, changed (removeAtPath).
func (m *compiledManifest) validateRemoval(doc, out *Node, path []int, kept int) error {
	if len(path) == 1 {
		changed := make([]int, kept)
		for at := range changed {
			changed[at] = path[0] + at
		}
		return m.validateChanged(out, changed...)
	}
	if len(out.Children) == len(doc.Children) {
		return m.validateChanged(out, path[0])
	}
	return m.validateChanged(out)
}

// blockIndexOf is where node stands among doc's top-level blocks, by identity, or -1: how an
// operation that moved blocks about finds a block it holds again, reading no node.
func blockIndexOf(doc, node *Node) int {
	for index, block := range doc.Children {
		if block == node {
			return index
		}
	}
	return -1
}

// shareUnchanged puts the block doc holds back into out at each of indexes where the copy the
// change made of it reads the same: a change that moved a block to where it already stood left
// that block as it was, and a path copy shares what it did not change.
func shareUnchanged(doc, out *Node, indexes ...int) {
	if len(out.Children) != len(doc.Children) {
		return
	}
	for _, index := range indexes {
		if index < 0 || index >= len(out.Children) {
			continue
		}
		if block := out.Children[index]; block != doc.Children[index] && block.EqualWithBlockIDs(doc.Children[index]) {
			out.Children[index] = doc.Children[index]
		}
	}
}
