package pmdoc

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
)

// EncodeBlocks is blocks as the JSON of ProseMirror, with every attribute that they hold. It checks
// no rule of the schema.
func EncodeBlocks(blocks []*Node) ([]byte, error) {
	encoded := make([]*jsonNode, len(blocks))
	for index, block := range blocks {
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

// UnknownIn names the first node, mark or attribute in block that this build does not know or cannot
// read, which block holds all the same, and is empty where there is none. It leaves the attributes of a
// typed block to its validation.
func UnknownIn(block *Node) string {
	manifest, unknown := active.Load(), ""
	Walk(block, func(node *Node) bool {
		if unknown == "" {
			unknown = manifest.unknownOn(node)
		}
		return unknown == ""
	})
	return unknown
}

func (m *compiledManifest) unknownOn(node *Node) string {
	if _, typed := m.types[node.Type]; !typed && !m.nodes[node.Type] {
		return fmt.Sprintf("the node %q", node.Type)
	}
	if name := node.Attrs.carried.first(); name != "" {
		return fmt.Sprintf("the attribute %q of a %q", name, node.Type)
	}
	for _, mark := range node.Marks {
		if !m.marks[mark.Type] {
			return fmt.Sprintf("the mark %q", mark.Type)
		}
		if name := mark.Attrs.carried.first(); name != "" {
			return fmt.Sprintf("the attribute %q of a %q", name, mark.Type)
		}
	}
	return ""
}

func (c carriedAttrs) first() string {
	for _, name := range slices.Sorted(maps.Keys(c)) {
		if c[name] != nil {
			return name
		}
	}
	return ""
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
