package pmdoc

import (
	"encoding/json"
	"fmt"
)

// JSONTreeDecoder reads and validates ProseMirror documents in its zero value.
type JSONTreeDecoder struct {
	subject string
	convert func(*jsonNode) (*Node, error)
}

// FromJSON decodes a tree using the reader's schema rules.
func (reader JSONTreeDecoder) FromJSON(b []byte) (*Node, error) {
	var j jsonNode
	if err := json.Unmarshal(b, &j); err != nil {
		subject := reader.subject
		if subject == "" {
			subject = "json"
		}
		return nil, fmt.Errorf("pmdoc: decode %s: %w", subject, err)
	}
	if reader.convert != nil {
		return reader.convert(&j)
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
