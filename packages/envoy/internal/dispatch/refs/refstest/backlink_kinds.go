// Package refstest holds test fixtures shared by refs and other packages, without importing refs.
// BacklinkKinds copies the node kinds refs.BacklinkCounts answers for. ViewBacklinkCountSQL and
// ViewBacklinkCounts provide the whole-view count the count's arms must add up to.
// Basea190916bBacklinkCountSQL is the oracle of the count kept in the background;
// RequireBacklinkCountsAreQ holds its stored counts to that oracle through the caller's
// BacklinkReads. TestTheOracleIsTheBaseStatement holds the base's statement to refs's own.
//
// The frozen statements at main 16d6d3e2 and 1c54deae cover the issue read's issue and ask
// counts. The 16d6d3e2 snapshot is an answer oracle and a slow control for refs plan checks.
// The 1c54deae snapshot is an answer oracle for issue reads across issues and viewers, and a slow
// control for the issue read's custom-plan buffer check. A change to count answers must update the
// affected equality expectations, retain the snapshots as plan controls, and list which counts
// differ and why in its pull request.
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
