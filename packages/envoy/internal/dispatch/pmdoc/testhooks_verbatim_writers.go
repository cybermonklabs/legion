package pmdoc

// The edit-cost probe's method for the writers behind P7's flag (verbatim_text.go).
// The measurement's diagnostic counts the flagged
// states of a window by the writer that flags them (`envoy-dispatch agent-edit-share`), and
// verbatim_writers_test.go holds VerbatimTextWriters to VerbatimTextCause through this method,
// found by reflection on the probe (BlockPrimitivesForTest, testhooks_edit_cost.go), so that
// test's file names no symbol only the head has and compiles in both trees.

// VerbatimTextWriters names the writers of the text a block holds that the renderer writes as it
// stands, in the order VerbatimTextWriters answers them.
func (editCostPrimitives) VerbatimTextWriters(block *Node, first bool) []string {
	return VerbatimTextWriters(block, first)
}
