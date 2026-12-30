package pmdoc

func (n *Node) toDisplayJSON() *jsonNode {
	return n.toDisplayJSONWithWork(nil)
}

func (n *Node) toDisplayJSONWithWork(work *displayJSONWork) *jsonNode {
	if work != nil {
		work.nodes++
	}
	j := &jsonNode{Type: n.Type, Attrs: jsonSafeAttrs(n.Attrs.asMap(n.Type, true)), Text: n.Text}
	if len(n.Marks) > 0 {
		j.Marks = make([]jsonMark, len(n.Marks))
		for index, mark := range n.Marks {
			j.Marks[index] = jsonMark{Type: mark.Type, Attrs: jsonSafeAttrs(mark.Attrs.asMap(mark.Type, true))}
		}
	}
	if len(n.Children) > 0 {
		j.Content = make([]*jsonNode, len(n.Children))
		for index, child := range n.Children {
			j.Content[index] = child.toDisplayJSONWithWork(work)
		}
	}
	return j
}
