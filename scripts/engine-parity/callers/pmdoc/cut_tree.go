//go:build engineparity

package pmdoc

import "encoding/json"

// Keeping the subtree in its original parse preserves the policies and the footnote context
// that a render followed by a fresh parse would lose.
func EngineParityDisplayContent(node *Node) json.RawMessage {
	return EngineParityDisplayTree(&Node{Type: "doc", Children: node.Children})
}

func EngineParityDisplayTree(node *Node) json.RawMessage {
	tree, err := json.Marshal(node.toDisplayJSON())
	if err != nil {
		panic("display content does not encode")
	}
	return tree
}
