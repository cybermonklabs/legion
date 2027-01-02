//go:build testhooks

package pmdoc

import (
	"encoding/json"
	"fmt"
)

// NodeJSONForTest is n as the JSON of ProseMirror, with every attribute that it holds. It checks no
// rule of the schema.
func NodeJSONForTest(n *Node) ([]byte, error) { return json.Marshal(heldJSON(n)) }

// NodeFromJSONForTest is the node that NodeJSONForTest wrote. It checks no rule of the schema.
func NodeFromJSONForTest(encoded []byte) (*Node, error) {
	var given jsonNode
	if err := json.Unmarshal(encoded, &given); err != nil {
		return nil, fmt.Errorf("pmdoc: decode a node: %w", err)
	}
	n := given.toNode()
	sortNodeMarks(n)
	return n, nil
}

func heldJSON(n *Node) *jsonNode {
	held := &jsonNode{Type: n.Type, Attrs: jsonSafeAttrs(n.Attrs.asMap(n.Type, false)), Text: n.Text}
	for _, mark := range n.Marks {
		held.Marks = append(held.Marks, jsonMark{Type: mark.Type, Attrs: jsonSafeAttrs(mark.Attrs.asMap(mark.Type, false))})
	}
	for _, child := range n.Children {
		held.Content = append(held.Content, heldJSON(child))
	}
	return held
}
