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

// ValidateEdit answers for next, which an edit made of d, what ValidateDocument does, and checks no top-level
// block that d holds too, since d is valid. A zero d holds none.
func (d ValidDocument) ValidateEdit(next *Node, operation string) (ValidDocument, error) {
	if d.doc == nil || next == nil || next.Type != "doc" {
		return ValidateDocument(next, operation)
	}
	schema := active.Load()
	if err := d.validateChanged(next); err != nil {
		return ValidDocument{}, err
	}
	return ValidDocument{doc: next, schema: schema}, nil
}

func (d ValidDocument) validateChanged(out *Node) error {
	if d.schema != active.Load() {
		return out.Validate()
	}
	broken := len(out.Children) == 0
	for _, blocks := range besideRuns(sharedRuns(d.doc.Children, out.Children), d.doc.Children, out.Children) {
		for _, block := range blocks {
			if err := validateNode(block, 1); err != nil {
				return err
			}
		}
		broken = broken || len(blocks) > 0 && contentBreak(BlockContentBlocks, blocks) != ""
	}
	if broken {
		return out.Validate()
	}
	return nil
}

func (d ValidDocument) validateChangedTransform(out *Node) error {
	if err := d.validateChanged(out); err != nil {
		return err
	}
	return refuseUncreatableEdit(d.doc, out)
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
