// Package refstest holds test fixtures shared by refs and other packages, without importing refs.
// BacklinkKinds copies the node kinds refs.BacklinkCounts answers for. ViewBacklinkCountSQL and
// ViewBacklinkCounts provide the whole-view count the count's arms must add up to.
//
// The frozen statements at main 16d6d3e2 and 1c54deae cover the issue read's issue and ask
// counts. The 16d6d3e2 snapshot is an answer oracle and a slow control for refs plan checks.
// The 1c54deae snapshot is an answer oracle for issue reads across issues and viewers, and a slow
// control for the issue read's custom-plan buffer check. A change to count answers must update the
// affected equality expectations, retain the snapshots as plan controls, and list which counts
// differ and why in its pull request.
//
// It also holds the SQL-only helpers of the block-text rule's tests (block_texts.go): the
// history turned into main's shape (AsMainLeavesThem), the contract migrations applied
// (ApplyContract), the spans held to the rule (RequireSpansConsistent) and to the old table, and
// main's statements of the block texts at e4cb76f8, frozen (main_e4cb76f8_block_texts.go).
package refstest

// BacklinkKinds is every node kind refs.BacklinkCounts answers for, sorted, a fresh slice for each
// caller: a copy of the keys of refs's arm table, which is what the count refuses a kind for not
// holding, held equal to them by refs's TestRefstestBacklinkKindsAreTheArmTablesKinds. A test
// outside refs counts the same kinds the count itself declares rather than keeping a list of its
// own (docs.TestGraphEdgesLosesEveryArmOverAMovedKind).
func BacklinkKinds() []string {
	return []string{"artifact", "ask", "ask_block", "block", "comment", "comment_block", "component",
		"constraint", "interaction", "issue", "lens", "lens_block", "lens_kind", "message", "message_block",
		"page", "person", "result", "risk", "role", "session"}
}
