package api

// patchIssues names a column of the update it builds in a file whose name starts as the judged
// writer's does, which is no writer.
func patchIssues(labels []string) {
	set := func(column string, value any) {}
	set("labels", labels) // want `^issuecolumns: internal/dispatch/api/issue_patch_bulk\.go writes an issue's status, labels or parent \(set\("labels", \.\.\.\)\)`
}
