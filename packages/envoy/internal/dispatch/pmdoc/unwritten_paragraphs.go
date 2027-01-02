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

func (r *renderer) withoutIdleLines(block *Node) *Node {
	idle := false
	Walk(block, func(node *Node) bool {
		idle = idle || !isTextblock(node.Type) && holdsUnwritten(node)
		return !idle
	})
	if !idle {
		return block
	}
	return r.leavingOutIdle(block, false)
}

func (r *renderer) leavingOutIdle(container *Node, tightAfter bool) *Node {
	if isTextblock(container.Type) || len(container.Children) == 0 {
		return container
	}
	frame := r.scope()
	if _, typed := typedBlock(container.Type); typed {
		r.enterTyped(container, "", 0)
	} else if !isList(container) {
		r.enter(container, definitionIndent)
	}
	out := &Node{Type: container.Type, Attrs: container.Attrs, Text: container.Text, Marks: container.Marks}
	tightList := isList(container) && !listSpread(container).Value()
	endsOwnLines := container.Type == "blockquote" || !isList(container) && container.Type != "list_item" && container.Type != "footnote_definition"
	for index, child := range container.Children {
		last := index == len(container.Children)-1 || firstWritten(container.Children[index+1:]) == nil
		after := tightAfter && last && !endsOwnLines
		if isList(container) {
			after = tightList && (!last || frame.quotes > 0 || frame.footnote != nil) || tightAfter && last
		}
		out.Children = append(out.Children, r.leavingOutIdle(child, after))
	}
	if holdsUnwritten(out) {
		out.Children = r.writtenLines(out, tightAfter && !endsOwnLines)
	}
	if !isList(container) {
		r.leave()
	}
	return out
}

func (r *renderer) writtenLines(container *Node, tightAfter bool) []*Node {
	item := container.Type == "list_item"
	tight := item && !listSpread(container).Value()
	opening := item && !isTask(container) && isUnwritten(container.Children[0])
	kept := container.Children[:1:1]
	for index, block := range container.Children[1:] {
		next := firstWritten(container.Children[index+2:])
		previous := kept[len(kept)-1]
		if isUnwritten(block) && (tight || tightAfter && next == nil || opening && len(kept) == 1 || isList(previous) && r.linesWouldSpace(previous, next)) {
			continue
		}
		kept = append(kept, block)
	}
	return kept
}

func (r *renderer) linesWouldSpace(list, next *Node) bool {
	spaced, _ := r.spacingAfterList(list, next)
	return spaced != nil && !listSpread(spaced).Value()
}

func settledBesideUnwritten(doc *Node) *Node {
	out := doc
	for index, block := range doc.Children {
		items := map[*Node]bool{}
		Walk(block, func(node *Node) bool {
			if node.Type == "list_item" && holdsUnwritten(node) {
				items[node] = true
			}
			return true
		})
		if len(items) == 0 {
			continue
		}
		back := readBackIdentified(block).Block
		if back == nil {
			continue
		}
		settled := map[*Node]*Node{}
		blockDerivedDifferences(block, back, func(node, read *Node, _ string) {
			if items[node] {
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
