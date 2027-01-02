// Package refstest holds test fixtures shared by refs and other packages, without importing refs.
// BacklinkKinds copies the node kinds refs.QueueBacklinkCounts answers for. EveryEdge reads every
// edge that those counts can count, and EdgeBacklinkCounts counts its rows, which the count's arms
// must add up to.
package refstest

// BacklinkKinds returns a fresh, sorted copy of the keys of refs' arm table
// for tests in packages that cannot import that table.
func BacklinkKinds() []string {
	return []string{"artifact", "ask", "ask_block", "block", "comment", "comment_block", "component",
		"constraint", "interaction", "issue", "lens", "lens_block", "lens_kind", "message", "message_block",
		"page", "person", "result", "risk", "role", "session"}
}
