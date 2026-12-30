package pmdoc

import (
	"encoding/json"
	"fmt"
)

// FromJSON reads a document in ProseMirror's JSON form, the form toJSON writes, and validates it.
// The tests read their fixtures' pm_json with it, and gen/renderblocks reads with it the documents
// gen/compare-writers.ts renders through each writer.
func FromJSON(b []byte) (*Node, error) {
	var j jsonNode
	if err := json.Unmarshal(b, &j); err != nil {
		return nil, fmt.Errorf("pmdoc: decode json: %w", err)
	}
	n := j.toNode()
	sortNodeMarks(n)
	if err := n.Validate(); err != nil {
		return nil, err
	}
	return n, nil
}

func (j *jsonNode) toNode() *Node {
	n := &Node{Type: j.Type, Attrs: decodeNodeAttrs(j.Type, j.Attrs, false, false), Text: j.Text}
	for _, m := range j.Marks {
		n.Marks = append(n.Marks, Mark{Type: m.Type, Attrs: decodeMarkAttrs(m.Type, m.Attrs, false)})
	}
	for _, c := range j.Content {
		n.Children = append(n.Children, c.toNode())
	}
	return n
}
