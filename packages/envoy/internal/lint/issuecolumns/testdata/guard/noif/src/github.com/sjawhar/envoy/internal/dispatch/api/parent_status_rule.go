package api // want `^issuecolumns: the rule finds no write of an issue's status, labels or parent in internal/dispatch/api/issue_patch\.go` `^issuecolumns: the rule finds no write of an issue's status, labels or parent in internal/dispatch/api/issue_create\.go` `^issuecolumns: the rule did not read internal/dispatch/api/issue_patch\.go, the judged writer`

// The guard as a statement with no if.
func refuseIssueWritePlan(writer, plan string) error {
	_ = refuseLegionStatusWrite(writer, plan) // want `^issuecolumns: internal/dispatch/api/parent_status_rule\.go: the first statement of refuseIssueWritePlan is not R26's guard`
	return nil
}

func refuseLegionStatusWrite(writer, plan string) error { return nil }
