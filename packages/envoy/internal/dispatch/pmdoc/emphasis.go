package pmdoc

// markedText reports whether nodes[index] is a text under a mark of markType; none is past either
// end.
func markedText(nodes []*Node, index int, markType string) bool {
	return index >= 0 && index < len(nodes) && nodes[index].Type == "text" && HasMark(nodes[index], markType)
}

// linked reports whether nodes[index] is a text under a link mark (markedText).
func linked(nodes []*Node, index int) bool {
	return markedText(nodes, index, "link")
}
