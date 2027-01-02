package pmdoc

import "slices"

func isUnwritten(block *Node) bool {
	return block.Type == "paragraph" && len(block.Children) == 0
}

func holdsUnwritten(container *Node) bool {
	return len(container.Children) > 1 && slices.ContainsFunc(container.Children, isUnwritten)
}

func firstWritten(blocks []*Node) *Node {
	if index := slices.IndexFunc(blocks, func(block *Node) bool { return !isUnwritten(block) }); index >= 0 {
		return blocks[index]
	}
	return nil
}

func (r *renderer) spacedAsItsLists(block *Node) *Node {
	if r.keepsUnwrittenLines || !leavesLinesBesideAList(block) {
		return block
	}
	alone := &renderer{
		footnoteLabels: r.footnoteLabels, breakLineHTML: r.breakLineHTML, bareEmptyCode: r.bareEmptyCode,
		spanBudget: r.spanBudget, otherListMarker: r.otherListMarker,
	}
	alone.block(block, "")
	if alone.err != nil {
		return block
	}
	read, err := parseMarkdown(blockReader, alone.b.String(), fromStart, dropLeadingMark, true, "", readBackBudget(), nil)
	alike := err == nil && readsAlike(&Node{Type: "doc", Children: []*Node{block}}, read, shapeOnly)
	if alike {
		blockSpreadDifferences(block, read.Children[0], func(*Node, *Node) { alike = false })
	}
	if alike {
		return block
	}
	return withoutUnwrittenLines(block)
}

func leavesLinesBesideAList(block *Node) bool {
	list, unwritten := false, false
	walkContainers(block, func(container *Node) {
		list = list || isList(container)
		unwritten = unwritten || holdsUnwritten(container)
	})
	return list && unwritten
}

func walkContainers(block *Node, visit func(*Node)) {
	if isTextblock(block.Type) {
		return
	}
	visit(block)
	for _, child := range block.Children {
		walkContainers(child, visit)
	}
}

func withoutUnwrittenLines(container *Node) *Node {
	if isTextblock(container.Type) || len(container.Children) == 0 {
		return container
	}
	out := &Node{Type: container.Type, Attrs: container.Attrs, Text: container.Text, Marks: container.Marks}
	for index, child := range container.Children {
		if index == 0 || !isUnwritten(child) {
			out.Children = append(out.Children, withoutUnwrittenLines(child))
		}
	}
	return out
}

func writesOneBlockBesideUnwritten(item *Node) bool {
	if item.Type != "list_item" || !holdsUnwritten(item) {
		return false
	}
	written := 0
	for _, block := range item.Children {
		if !isUnwritten(block) {
			written++
		}
	}
	return written <= 1
}
