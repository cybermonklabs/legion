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
		spanBudget: r.spanBudget, otherListMarker: r.otherListMarker, keepsUnwrittenLines: true,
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

func settledBesideUnwritten(doc *Node) *Node {
	out := doc
	for index, block := range doc.Children {
		spaced := map[*Node]bool{}
		walkContainers(block, func(container *Node) {
			for _, child := range container.Children {
				if child.Type == "list_item" && holdsUnwritten(child) && (listSpread(container).Value() || listSpread(child).Value()) {
					spaced[container], spaced[child] = true, true
				}
			}
		})
		if len(spaced) == 0 {
			continue
		}
		back := readBackIdentified(block).Block
		if back == nil {
			continue
		}
		settled := map[*Node]*Node{}
		blockDerivedDifferences(block, back, func(node, read *Node, _ string) {
			if spaced[node] {
				settled[node] = read
			}
		})
		if len(settled) == 0 {
			continue
		}
		if out == doc {
			out = &Node{Type: doc.Type, Attrs: doc.Attrs, Children: slices.Clone(doc.Children)}
		}
		out.Children[index] = withDerived(block, settled, nil)
	}
	return out
}
