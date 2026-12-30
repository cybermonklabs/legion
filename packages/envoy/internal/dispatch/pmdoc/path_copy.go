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

func (d ValidDocument) validateChanged(out *Node) error {
	if d.layout != nil && d.layout.Schema() != ServedSchema() {
		return ErrSchemaChangedTwice
	}
	first, end := changedBlocks(d.doc, out)
	for _, block := range out.Children[first:end] {
		if err := validateNodeWithLayout(block, 1, d.layout); err != nil {
			return err
		}
	}
	if contentBreakWithStandIns(BlockContentBlocks, out.Children, d.layout != nil) != "" {
		return validateNodeWithLayout(out, 0, d.layout)
	}
	if d.layout != nil && d.layout.Schema() != ServedSchema() {
		return ErrSchemaChangedTwice
	}
	return nil
}

func (d ValidDocument) validateChangedTransform(out *Node) error {
	if err := d.validateChanged(out); err != nil {
		return err
	}
	err := refuseUncreatableIn(out.Children, func() *Node { return d.doc }, true, d.layout)
	if d.layout != nil && d.layout.Schema() != ServedSchema() {
		return ErrSchemaChangedTwice
	}
	return err
}

func changedBlocks(doc, out *Node) (first, end int) {
	shared := min(len(doc.Children), len(out.Children))
	for first < shared && out.Children[first] == doc.Children[first] {
		first++
	}
	end = len(out.Children)
	for at := len(doc.Children); end > first && at > first && out.Children[end-1] == doc.Children[at-1]; at-- {
		end--
	}
	return first, end
}
