package pmdoc

import (
	"encoding/json"
	"fmt"
)

// FromJSON decodes ProseMirror JSON, the shape Node.JSON writes, into a tree held to the schema.
// Clients build the trees they hand the Markdown-write route, so null nodes and excessive depth
// must be refused before conversion, not left for the recursive walks after it.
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
