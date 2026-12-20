package api // want `^issueroute: internal/dispatch/api/issue_patch\.go holds 2 set\("route", \.\.\.\) calls the rule can see, want 1`

// writeIssue names the route twice.
func writeIssue(route any) {
	set := func(column string, value any) {}
	set("route", route)
	set("route", nil)
}
