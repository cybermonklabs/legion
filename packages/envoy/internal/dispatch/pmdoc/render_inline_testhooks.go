//go:build testhooks

package pmdoc

var inlineTextWriter func(*renderer, *Node, *inlinePosition, string, escapeContext)

func (r *renderer) writesTextForTest(node *Node, position *inlinePosition, prefix string, context escapeContext) bool {
	if inlineTextWriter == nil {
		return false
	}
	inlineTextWriter(r, node, position, prefix, context)
	return true
}
