package pmdoc

import (
	"encoding/json"
	"fmt"
)

// FromJSON decodes ProseMirror JSON, the shape Node.JSON writes and the editor's engine answers
// for a parse (Node.toJSON in ProseMirror, the input of the browser's documentFromJSON), into a
// tree held to the schema. It is the server's way in from the engine, so it trusts nothing about
// its input: a node nested past MaxTreeDepth is refused before it is built, every node's and
// mark's attributes are decoded as a Yjs read decodes them (decodeNodeAttrs, decodeMarkAttrs),
// marks are put in the schema's order, and the tree is validated (Node.Validate) before it is
// answered.
func FromJSON(b []byte) (*Node, error) {
	var j jsonNode
	if err := json.Unmarshal(b, &j); err != nil {
		return nil, fmt.Errorf("pmdoc: decode ProseMirror JSON: %w", err)
	}
	n, err := j.toNode(0)
	if err != nil {
		return nil, err
	}
	sortNodeMarks(n)
	if err := n.Validate(); err != nil {
		return nil, err
	}
	return n, nil
}

func (j *jsonNode) toNode(depth int) (*Node, error) {
	if err := treeDepthError(depth); err != nil {
		return nil, err
	}
	if j == nil {
		return nil, fmt.Errorf("%w: a null node in ProseMirror JSON", ErrSchema)
	}
	n := &Node{Type: j.Type, Attrs: decodeNodeAttrs(j.Type, j.Attrs, false, false), Text: j.Text}
	for _, m := range j.Marks {
		n.Marks = append(n.Marks, Mark{Type: m.Type, Attrs: decodeMarkAttrs(m.Type, m.Attrs, false)})
	}
	for _, c := range j.Content {
		child, err := c.toNode(depth + 1)
		if err != nil {
			return nil, err
		}
		n.Children = append(n.Children, child)
	}
	return n, nil
}
