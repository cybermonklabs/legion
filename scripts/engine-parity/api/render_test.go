//go:build engineparity

package pmdoc

// The writer: a tree's Markdown (Render), and the offsets and written attributes of each
// identified block (RenderWithBlockOffsets), with whether the two write the same bytes.
func init() {
	parityRender = Render
	parityWriteFacts["offsets"] = func(tree *Node) (any, error) {
		markdown, offsets, err := RenderWithBlockOffsets(tree)
		if err != nil {
			return nil, err
		}
		rendered, err := Render(tree)
		return map[string]any{"offsets": offsets, "same_markdown": rendered == markdown}, err
	}
}
