package pmdoc

// The edit-cost probe exposes the writers behind VerbatimTextCause for agent-edit-share's
// diagnostic. Tests discover it by reflection on BlockPrimitivesForTest, allowing the same
// test source to compile in the Job's comparison checkout without this method.

// VerbatimTextWriters names the writers of the text a block holds that the renderer writes as it
// stands, in the order VerbatimTextWriters answers them.
func (editCostPrimitives) VerbatimTextWriters(block *Node, first bool) []string {
	return VerbatimTextWriters(block, first)
}
