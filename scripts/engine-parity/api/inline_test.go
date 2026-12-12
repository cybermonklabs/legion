//go:build engineparity

package pmdoc

// One textblock's inline Markdown (ParseInline), its nodes held in a document's one paragraph.
func init() {
	parityReaders["inline"] = func(markdown string) (*Node, error) {
		nodes, err := ParseInline(markdown, NewWriteBudget())
		if err != nil {
			return nil, err
		}
		return &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: nodes}}}, nil
	}
}
