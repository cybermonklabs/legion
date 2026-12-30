package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

func measuredEditRendering(tree *pmdoc.SparseDocument, markdown string, layout *pmdoc.Layout) error {
	if layout == nil || layout.BlocksMeasured() || layout.HoldsDocumentTotals() {
		return nil
	}
	return layout.MeasureBlocks(markdown, func(index int) (*pmdoc.Node, error) {
		block, read := tree.Block(index)
		if !read {
			return nil, pmdoc.ErrStandIn
		}
		return block, nil
	})
}
