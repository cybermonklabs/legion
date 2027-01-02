package pmdoc

import (
	"encoding/json"
	"fmt"
	"slices"
)

// EncodeBlocks is blocks as the JSON of ProseMirror, with every attribute that they hold. It checks
// no rule of the schema.
func EncodeBlocks(blocks []*Node) ([]byte, error) {
	encoded := make([]*jsonNode, len(blocks))
	for index, block := range blocks {
		if holdsNil(block) {
			return nil, fmt.Errorf("%w: nil node", ErrSchema)
		}
		encoded[index] = block.toJSON()
	}
	return json.Marshal(encoded)
}

// DecodeBlocks is the blocks that EncodeBlocks encoded. It checks no rule of the schema.
func DecodeBlocks(encoded []byte) ([]*Node, error) {
	var given []jsonNode
	if err := json.Unmarshal(encoded, &given); err != nil {
		return nil, fmt.Errorf("pmdoc: decode blocks: %w", err)
	}
	blocks := make([]*Node, len(given))
	for index := range given {
		blocks[index] = given[index].toNode()
		sortNodeMarks(blocks[index])
	}
	return blocks, nil
}

func holdsNil(n *Node) bool {
	return n == nil || slices.ContainsFunc(n.Children, holdsNil)
}

func (n *Node) toJSON() *jsonNode {
	j := &jsonNode{Type: n.Type, Attrs: jsonSafeAttrs(n.Attrs.asMap(n.Type, false)), Text: n.Text}
	for _, m := range n.Marks {
		j.Marks = append(j.Marks, jsonMark{Type: m.Type, Attrs: jsonSafeAttrs(m.Attrs.asMap(m.Type, false))})
	}
	for _, c := range n.Children {
		j.Content = append(j.Content, c.toJSON())
	}
	return j
}
