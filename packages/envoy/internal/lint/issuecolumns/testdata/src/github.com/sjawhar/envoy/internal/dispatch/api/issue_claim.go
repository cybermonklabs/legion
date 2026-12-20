package api

// claimIssue writes the status beside the judged writer's file, which is no writer.
func claimIssue(exec func(string, ...any)) {
	exec("update issues set status = 'in_progress' where key = $1") // want `^issuecolumns: internal/dispatch/api/issue_claim\.go writes an issue's status, labels or parent`
}
