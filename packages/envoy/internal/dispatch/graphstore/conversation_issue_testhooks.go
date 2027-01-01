//go:build testhooks

package graphstore

// TakeNoIssueNodes makes Write and WriteEach write no issue's node beside the requirements and
// checks they write, until restore runs: the control of a test that holds a writer of either kind
// to its issue's node row. They still run OnConversationWritten's hook for those issues. A test
// that calls it runs alone, since every write of either kind reads what it clears.
func TakeNoIssueNodes() (restore func()) {
	prior := issueNodesTaken
	issueNodesTaken = false
	return func() { issueNodesTaken = prior }
}
