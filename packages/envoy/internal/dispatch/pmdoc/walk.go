package pmdoc

import "github.com/sjawhar/envoy/internal/dispatch/text"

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

func walk(doc *Node, visit func(n *Node, path []int, pos, end int) bool) {
	if doc == nil || visit == nil {
		return
	}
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

func isOpaqueNodeType(nodeType string) bool {
	return nodeType == "text" || isLeafNodeType(nodeType)
}

func opaqueNodeSize(nodeType, value string) int {
	if nodeType == "text" {
		return text.Units16(value)
	}
	return 1
}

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
