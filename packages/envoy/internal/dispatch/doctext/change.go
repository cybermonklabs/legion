package doctext

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

// Within is the bytes of a block's stored text that a change replaces.
type Within struct{ From, To int }

// Change is the blocks that stand in place of the stored blocks From to To of a document, and their
// text. With Inside, Written is the text of a part of the one block that it replaces. Grew is how much
// more the new text counts than the text that it replaces.
type Change struct {
	From, To int
	Blocks   []*pmdoc.Node
	Written  Writing
	Inside   *Within
	Grew     Counts
}
