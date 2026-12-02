package api // want `^issuecolumns: the rule finds no write of an issue's status, labels or parent in internal/dispatch/api/issue_create\.go` `^issuecolumns: the rule did not read internal/dispatch/api/parent_status_rule\.go, which declares refuseIssueWritePlan`

func refuseIssueWritePlan(writer, plan string) error { return nil }

// writeIssue calls the plan's check as a function, which the rule reads as its call.
func writeIssue(status string) error {
	if err := refuseIssueWritePlan("writer", "plan"); err != nil { // allowed: a call of refuseIssueWritePlan as a function
		return err
	}
	set := func(column string, value any) {}
	set("status", status)
	return nil
}
