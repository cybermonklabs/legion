package pmdoc

import (
	"encoding/json"
	"fmt"
)

func DecodeDisplayTree(encoded []byte) (*Node, error) {
	var read jsonNode
	if err := json.Unmarshal(encoded, &read); err != nil {
		return nil, fmt.Errorf("pmdoc: decode the display tree: %w", err)
	}
	if read.Type == "" {
		return nil, fmt.Errorf("pmdoc: decode the display tree: the root names no type")
	}
	return read.displayNode()
}

func (j *jsonNode) displayNode() (*Node, error) {
	node := &Node{Type: j.Type, Attrs: decodeNodeAttrs(j.Type, j.Attrs, false, false), Text: j.Text}
	if c, ok := nodeAttrCodecs[j.Type]; ok {
		node.Attrs.Core = c.fill(node.Attrs.Core, node.Attrs.carried)
	}
	if len(j.Marks) > 0 {
		node.Marks = make([]Mark, len(j.Marks))
		for index, mark := range j.Marks {
			if mark.Type == "" {
				return nil, fmt.Errorf("pmdoc: decode the display tree: a mark of a %s node names no type", j.Type)
			}
			attrs := decodeMarkAttrs(mark.Type, mark.Attrs, false)
			if c, ok := markAttrCodecs[mark.Type]; ok {
				attrs.Core = c.fill(attrs.Core, attrs.carried)
			}
			node.Marks[index] = Mark{Type: mark.Type, Attrs: attrs}
		}
	}
	if len(j.Content) > 0 {
		node.Children = make([]*Node, len(j.Content))
		for index, child := range j.Content {
			if child == nil || child.Type == "" {
				return nil, fmt.Errorf("pmdoc: decode the display tree: a child of a %s node names no type", j.Type)
			}
			read, err := child.displayNode()
			if err != nil {
				return nil, err
			}
			node.Children[index] = read
		}
	}
	return node, nil
}
