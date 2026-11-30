// Package refstest holds what the tests of refs and of other packages read of refs and no code of
// refs reads: the node kinds refs.BacklinkCounts answers for (BacklinkKinds), and the count's
// statement as refs.backlinkCountSQL wrote it at main 16d6d3e2ae80, for the shapes the issue read
// sends (Main16d6d3e2BacklinkCountSQL), which the count's tests hold refs's statement to. It is an
// ordinary package rather than a _test.go file because Go cannot share test-only code across
// packages, and it imports nothing of refs, so refs's own tests can import it: refs's
// TestRefstestBacklinkKindsAreTheArmTablesKinds holds the copy of the kinds kept here to refs's
// own table.
//
// api's TestBacklinkCountEqualsTodaysStatement and TestIssueReadAnswerUnchangedInEveryForm hold
// every later count to that statement, so a change that means only to make the count cheaper is
// held to it as it is. A change that means a count to answer otherwise replaces its files with the
// statement of main at the change's own base, names them and the oracle by that commit, and says
// in its pull request which counts now differ and why.
package refstest

// BacklinkKinds is every node kind refs.BacklinkCounts answers for, sorted, a fresh slice for each
// caller: a copy of the keys of refs's arm table, which is what the count refuses a kind for not
// holding, held equal to them by refs's TestRefstestBacklinkKindsAreTheArmTablesKinds. A test
// outside refs counts the same kinds the count itself declares rather than keeping a list of its
// own (docs.TestGraphEdgesLosesEveryArmOverAMovedKind).
func BacklinkKinds() []string {
	return []string{"artifact", "ask", "ask_block", "block", "comment", "comment_block", "component",
		"issue", "message", "message_block", "page", "person", "role", "session"}
}
