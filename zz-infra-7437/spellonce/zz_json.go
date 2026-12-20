package pmdoc

// Scratch for INFRA-7437's loss-line comparison: never merged. FromJSON, which only pmdoc's tests
// hold, for a test of another package.

import "encoding/json"

// ZZFromJSON decodes the ProseMirror JSON Node.JSON writes.
func ZZFromJSON(b []byte) (*Node, error) {
	var j jsonNode
	if err := json.Unmarshal(b, &j); err != nil {
		return nil, err
	}
	n := zzToNode(&j)
	sortNodeMarks(n)
	return n, n.Validate()
}

func zzToNode(j *jsonNode) *Node {
	n := &Node{Type: j.Type, Attrs: decodeNodeAttrs(j.Type, j.Attrs, false, false), Text: j.Text}
	for _, m := range j.Marks {
		n.Marks = append(n.Marks, Mark{Type: m.Type, Attrs: decodeMarkAttrs(m.Type, m.Attrs, false)})
	}
	for _, c := range j.Content {
		n.Children = append(n.Children, zzToNode(c))
	}
	return n
}
