package api // want `^issuecolumns: the rule finds no write of an issue's status, labels or parent in internal/dispatch/api/issue_create\.go`

type checks struct{}

func (checks) parentStatusConflictOf(writer, plan string) error { return nil }

// writeIssue calls the plan's check through a selector, which the rule reads as its call.
func writeIssue(c checks, status string) error {
	if err := c.parentStatusConflictOf("writer", "plan"); err != nil { // allowed: a call of parentStatusConflictOf through a selector
		return err
	}
	set := func(column string, value any) {}
	set("status", status)
	return nil
}
