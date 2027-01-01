package pmdoc

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"

func Walk(doc *Node, visit func(*Node) bool) {
	if doc == nil || visit == nil {
		return
	}
	walkNodes(doc, visit)
}

func walkNodes(node *Node, visit func(*Node) bool) bool {
	countTreeWork(1)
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

type treeWalk func(visit func(n *Node, path []int, pos, end int) bool)

func walkOf(doc *Node) treeWalk {
	return func(visit func(n *Node, path []int, pos, end int) bool) { walk(doc, visit) }
}

func walk(doc *Node, visit func(n *Node, path []int, pos, end int) bool) {
	if doc == nil || visit == nil {
		return
	}
	walkFrom(doc, nil, 0, visit)
}

func walkFrom(node *Node, path []int, pos int, visit func(n *Node, path []int, pos, end int) bool) bool {
	sizes := make([]int, 0, walkedCount(node))
	measure(node, &sizes)
	_, all := walkNode(node, path, pos, sizes, 0, visit)
	return all
}

func walkNode(node *Node, path []int, pos int, sizes []int, index int, visit func(n *Node, path []int, pos, end int) bool) (int, bool) {
	end := pos + sizes[index]
	if !visit(node, path, pos, end) {
		return 0, false
	}
	index++
	if isOpaqueNodeType(node.Type) {
		return index, true
	}

	childPos := pos + boundaryTokens(node.Type)/2
	for childIndex, child := range node.Children {
		size := sizes[index]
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

func measure(node *Node, sizes *[]int) int {
	countTreeWork(1)
	slot := 0
	if sizes != nil {
		slot = len(*sizes)
		*sizes = append(*sizes, 0)
	}
	size := 0
	switch {
	case node == nil:
	case isOpaqueNodeType(node.Type):
		size = opaqueNodeSize(node.Type, node.Text)
	default:
		size = boundaryTokens(node.Type)
		for _, child := range node.Children {
			size += measure(child, sizes)
		}
	}
	if sizes != nil {
		(*sizes)[slot] = size
	}
	return size
}

func walkedCount(node *Node) int {
	count := 1
	if node == nil || isOpaqueNodeType(node.Type) {
		return count
	}
	for _, child := range node.Children {
		count += walkedCount(child)
	}
	return count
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
