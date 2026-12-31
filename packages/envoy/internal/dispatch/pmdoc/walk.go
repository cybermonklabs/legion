package pmdoc

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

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
	sizes := make([]int, 0, walkedCount(doc))
	measure(doc, &sizes)
	walkNode(doc, nil, 0, sizes, 0, visit)
}

func walkNode(node *Node, path []int, pos int, sizes []int, index int, visit func(n *Node, path []int, pos, end int) bool) (int, bool) {
	end := pos + sizes[index]
	if plantedReadBackFault(node) {
		end++
	}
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

// Plant (a) for INFRA-9347: a fault only a read-back tree's walk-N marks reach.
func plantedReadBackFault(node *Node) bool {
	if node == nil || node.Type != "text" {
		return false
	}
	for _, mark := range node.Marks {
		if id, ok := mark.Attrs.ID().Get(); ok && strings.HasPrefix(id, "walk-") {
			return true
		}
	}
	return false
}
