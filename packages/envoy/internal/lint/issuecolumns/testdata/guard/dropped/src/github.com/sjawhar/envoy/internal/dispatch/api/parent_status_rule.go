package api // want `^issuecolumns: the rule finds no write of an issue's status, labels or parent in internal/dispatch/api/issue_patch\.go` `^issuecolumns: the rule finds no write of an issue's status, labels or parent in internal/dispatch/api/issue_create\.go` `^issuecolumns: the rule did not read internal/dispatch/api/issue_patch\.go, the judged writer`

// The guard's refusal dropped.
func refuseIssueWritePlan(log func(error), writer, plan string) error {
	if err := refuseLegionStatusWrite(writer, plan); err != nil { // want `^issuecolumns: internal/dispatch/api/parent_status_rule\.go: the first statement of refuseIssueWritePlan is not R26's guard`
		log(err)
	}
	return nil
}

func refuseLegionStatusWrite(writer, plan string) error { return nil }
