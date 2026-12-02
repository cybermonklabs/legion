package api // want `^issuecolumns: the rule finds no write of an issue's status, labels or parent in internal/dispatch/api/issue_patch\.go, which issuecolumns\.Writers names, so it proves nothing there` `^issuecolumns: the rule finds no write of an issue's status, labels or parent in internal/dispatch/api/issue_create\.go` `^issuecolumns: internal/dispatch/api/issue_patch\.go writes an issue's status, labels and parent and does not call refuseIssueWritePlan, so neither R26 nor R24 judges its writes`

type server struct{}

func (s *server) refuseIssueWritePlanLater(writer, plan string) {}

// writeIssue writes no judged column, and names the plan's check in no call of it: the deleted
// control's mention in a string, its method value and a call of another name.
func (s *server) writeIssue(log func(string), title string) {
	log("refuseIssueWritePlan")
	judge := s.refuseIssueWritePlan
	_ = judge
	s.refuseIssueWritePlanLater("writer", "plan")
	set := func(column string, value any) {}
	set("title", title)
}
