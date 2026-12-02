package api // want `^issuecolumns: the rule finds no write of an issue's status, labels or parent in internal/dispatch/api/issue_patch\.go` `^issuecolumns: the rule finds no write of an issue's status, labels or parent in internal/dispatch/api/issue_create\.go` `^issuecolumns: the rule did not read internal/dispatch/api/issue_patch\.go, the judged writer` `^issuecolumns: internal/dispatch/api/parent_status_rule\.go: it declares no function refuseIssueWritePlan, so R26 does not judge first`

// The guard first in another function: the file declares no refuseIssueWritePlan.
func refuseIssueWritePlanLater(writer, plan string) error {
	if err := refuseLegionStatusWrite(writer, plan); err != nil {
		return err
	}
	return nil
}

func refuseLegionStatusWrite(writer, plan string) error { return nil }
