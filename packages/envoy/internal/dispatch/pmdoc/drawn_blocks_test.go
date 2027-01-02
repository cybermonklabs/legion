package pmdoc

func heading(level int, text string) *Node {
	node := &Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{ID: Some(""), Level: Some(float64(level))}}}
	if text != "" {
		node.Children = []*Node{{Type: "text", Text: text}}
	}
	return node
}
