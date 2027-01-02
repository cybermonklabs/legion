package pmdoc

import "slices"

func pathCopy(root *Node, path []int) (out, at *Node) {
	out = shallowCopy(root)
	return out, copiedPath(root, out, path)
}

func pathCopyHolding(root *Node, path []int, children []*Node) (out, at *Node) {
	if len(path) == 0 {
		out = copyHolding(root, children)
		return out, out
	}
	out, parent := pathCopy(root, path[:len(path)-1])
	index := path[len(path)-1]
	at = copyHolding(parent.Children[index], children)
	parent.Children[index] = at
	return out, at
}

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

func shallowCopy(node *Node) *Node {
	return copyHolding(node, slices.Clone(node.Children))
}

func copyHolding(node *Node, children []*Node) *Node {
	return &Node{
		Type:     node.Type,
		Attrs:    cloneAttrs(node.Attrs),
		Text:     node.Text,
		Marks:    cloneMarks(node.Marks),
		Children: children,
	}
}

func withChangedChildren(node, out *Node, change func(child *Node) *Node) *Node {
	for index, child := range node.Children {
		changed := change(child)
		if changed == child {
			continue
		}
		if out == node {
			out = shallowCopy(node)
		}
		out.Children[index] = changed
	}
	return out
}

func (d ValidDocument) validateChanged(out *Node) error {
	if d.schema != active.Load() {
		return out.Validate()
	}
	first, end := ChangedBlocks(d.doc.Children, out.Children)
	if err := validateChangedChildren(d.doc.Children, out.Children, 1); err != nil {
		return err
	}
	if len(out.Children) == 0 || first < end && contentBreak(BlockContentBlocks, out.Children[first:end]) != "" {
		return out.Validate()
	}
	return nil
}

func (d ValidDocument) validateInPlaceOf(before, after *Node, depth int) error {
	if d.schema != active.Load() {
		return validateNode(after, depth)
	}
	return validateBeside(before, after, depth)
}

func validateBeside(before, after *Node, depth int) error {
	if err := validateOwn(after, depth); err != nil {
		return err
	}
	if err := validateChangedChildren(before.Children, after.Children, depth+1); err != nil {
		return err
	}
	return validateContent(after)
}

func validateChangedChildren(before, after []*Node, depth int) error {
	first, end := ChangedBlocks(before, after)
	for index := first; index < end; index++ {
		child := after[index]
		var err error
		switch {
		case child == nil || len(before) != len(after):
			err = validateNode(child, depth)
		case child != before[index]:
			err = validateBeside(before[index], child, depth)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (d ValidDocument) validateChangedTransform(out *Node) error {
	if err := d.validateChanged(out); err != nil {
		return err
	}
	return refuseUncreatableChange(out, d.doc, d.holdsUnnamedTypedBlock())
}

// ChangedBlocks is the stretch of after that before does not hold: what stands outside of it is the
// same node in both, at the start or at the end.
func ChangedBlocks(before, after []*Node) (first, end int) {
	shared := min(len(before), len(after))
	for first < shared && after[first] == before[first] {
		first++
	}
	end = len(after)
	for at := len(before); end > first && at > first && after[end-1] == before[at-1]; at-- {
		end--
	}
	return first, end
}

// NodesMade is each node of after that before does not hold at its place, in the order of after. One
// that only moved stands among them, where the nodes beside it changed too.
func NodesMade(before, after *Node) []*Node {
	var made []*Node
	eachChangedNode(before.Children, after.Children, func(*Node) {}, func(node *Node) { made = append(made, node) })
	return made
}

func eachChangedNode(before, after []*Node, gone, made func(*Node)) {
	eachChange(before, after, func(was, now *Node) {
		if was != nil {
			gone(was)
		}
		if now != nil {
			made(now)
		}
	})
}

func eachChange(before, after []*Node, visit func(was, now *Node)) {
	first, end := ChangedBlocks(before, after)
	before, after = before[first:len(before)-(len(after)-end)], after[first:end]
	kept := func(was, now *Node) bool { return was == now }
	for _, stretch := range changedStretches(keptInOrder(before, after, kept)) {
		old, next := before[stretch.old.first:stretch.old.end], after[stretch.next.first:stretch.next.end]
		if len(old) != len(next) {
			for _, node := range old {
				visitAll(node, func(node *Node) { visit(node, nil) })
			}
			for _, node := range next {
				visitAll(node, func(node *Node) { visit(nil, node) })
			}
			continue
		}
		for index, node := range next {
			countTreeWork(2)
			visit(old[index], node)
			eachChange(old[index].Children, node.Children, visit)
		}
	}
}

func visitAll(node *Node, visit func(*Node)) {
	Walk(node, func(node *Node) bool {
		visit(node)
		return true
	})
}
