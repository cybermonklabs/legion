package pmdoc

import "github.com/sjawhar/envoy/internal/dispatch/text"

// Walk visits every node in document order without calculating positions. Returning false stops the
// whole traversal, not just the node's subtree: a visitor that only means to pass over a node's
// children returns true and ignores them as they are visited.
func Walk(doc *Node, visit func(*Node) bool) {
	if doc == nil || visit == nil {
		return
	}
	walkNodes(doc, visit)
}

func walkNodes(node *Node, visit func(*Node) bool) bool {
	if !visit(node) {
		return false
	}
	for _, child := range node.Children {
		if !walkNodes(child, visit) {
			return false
		}
	}
	return true
}

// walk visits every node in document order. pos and end are the node's
// half-open ProseMirror range; path indexes the node from doc.
//
// Paths are valid only for the duration of visit. Returning false stops the
// traversal.
//
// Sizes are measured before the first visit, so a visitor must not change any
// node's Type, Text or Children, the visited node's included.
func walk(doc *Node, visit func(n *Node, path []int, pos, end int) bool) {
	if doc == nil || visit == nil {
		return
	}
	// Every subtree is measured once, before the first visit. The same first pass counts the
	// nodes and the deepest path, so both the sizes and the visitor's reusable path are allocated
	// once rather than growing (and copying) a separate path for each branch.
	count, depth := walkedDimensions(doc)
	sizes := make([]int32, 0, count)
	measure(doc, &sizes)
	walkNode(doc, make([]int, 0, depth), 0, sizes, 0, visit)
}

func walkNode(node *Node, path []int, pos int, sizes []int32, index int, visit func(n *Node, path []int, pos, end int) bool) (int, bool) {
	end := pos + int(sizes[index])
	// The root's path is nil.
	visitedPath := path
	if len(visitedPath) == 0 {
		visitedPath = nil
	}
	if !visit(node, visitedPath, pos, end) {
		return 0, false
	}
	index++
	if isOpaqueNode(node) {
		return index, true
	}

	childPos := pos + boundaryTokens(node.Type)/2
	for childIndex, child := range node.Children {
		size := int(sizes[index])
		var ok bool
		if index, ok = walkNode(child, append(path, childIndex), childPos, sizes, index, visit); !ok {
			return 0, false
		}
		childPos += size
	}
	return index, true
}

func nodeSize(node *Node) int {
	return measure(node, nil)
}

// measure returns node's ProseMirror size. With sizes non-nil it also appends the size of node and
// of every node the walk descends to below it, in pre-order, which is the order walk visits them:
// node's slot is reserved before its children are measured and filled once their sizes are summed.
// nodeSize and walk share this one rule, so a node's size is the same wherever it is asked for.
func measure(node *Node, sizes *[]int32) int {
	slot := 0
	if sizes != nil {
		slot = len(*sizes)
		*sizes = append(*sizes, 0)
	}
	size := 0
	switch {
	case node == nil:
	case node.Unfilled():
		size = node.standInSize()
	case isOpaqueNodeType(node.Type):
		size = opaqueNodeSize(node.Type, node.Text)
	default:
		size = boundaryTokens(node.Type)
		for _, child := range node.Children {
			size += measure(child, sizes)
		}
	}
	if sizes != nil {
		(*sizes)[slot] = int32(size)
	}
	return size
}

// walkedDimensions is how many nodes walk visits from node down, node included, and the longest
// path it gives a visitor: measure's descent, counted without measuring. Both counts set capacity
// alone; an underestimate costs a regrowth, never a different range or path.
func walkedDimensions(node *Node) (count, depth int) {
	count = 1
	if node == nil || isOpaqueNode(node) {
		return count, 0
	}
	for _, child := range node.Children {
		children, childDepth := walkedDimensions(child)
		count += children
		depth = max(depth, childDepth+1)
	}
	return count, depth
}

// isOpaqueNode reports whether node is one walk visits without entering its children: a node of an
// opaque type, or an unfilled stand-in, which holds none of its block's content and stands for all
// of it (sparse.go).
func isOpaqueNode(node *Node) bool {
	return node.Unfilled() || isOpaqueNodeType(node.Type)
}

// isOpaqueNodeType reports whether a node of nodeType is one walk visits without entering its
// children, which take no position: a text run or a leaf.
func isOpaqueNodeType(nodeType string) bool {
	return nodeType == "text" || isLeafNodeType(nodeType)
}

func opaqueNodeSize(nodeType, value string) int {
	if nodeType == "text" {
		return text.Units16(value)
	}
	return 1
}

// boundaryTokens is the positions a node of nodeType that is not opaque adds around its children:
// an opening and a closing token, so its children start one past its own position, except for the
// document, which has neither.
func boundaryTokens(nodeType string) int {
	if nodeType == "doc" {
		return 0
	}
	return 2
}

func isLeafNodeType(nodeType string) bool {
	switch nodeType {
	case "hr", "hardbreak", "image", "html", "footnote_reference":
		return true
	default:
		return false
	}
}
