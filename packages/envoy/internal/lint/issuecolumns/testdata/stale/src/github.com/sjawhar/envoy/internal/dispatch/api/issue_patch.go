package api // want `^issuecolumns: the rule finds no write of an issue's status, labels or parent in internal/dispatch/api/issue_patch\.go, which issuecolumns\.Writers names, so it proves nothing there` `^issuecolumns: the rule finds no write of an issue's status, labels or parent in internal/dispatch/api/issue_create\.go` `^issuecolumns: internal/dispatch/api/issue_patch\.go writes an issue's status, labels and parent and does not call parentStatusConflictOf, so R24 does not judge its writes`

func parentStatusConflictOfLater(writer, plan string) {}

// writeIssue writes no judged column, and names the plan's check in no call of it: a mention in a
// string, its function value and a call of another name.
func writeIssue(log func(string), title string) {
	log("parentStatusConflictOf")
	judge := parentStatusConflictOf
	_ = judge
	parentStatusConflictOfLater("writer", "plan")
	set := func(column string, value any) {}
	set("title", title)
}
