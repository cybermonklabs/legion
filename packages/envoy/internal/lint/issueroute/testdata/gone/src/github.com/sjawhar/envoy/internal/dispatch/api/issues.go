package api // want `^issueroute: internal/dispatch/api/issue_patch\.go holds 0 set\("route", \.\.\.\) calls the rule can see, want 1: if the write moved or was renamed`

// readIssue is what is left of the package: the PATCH's file is gone.
func readIssue(query func(string, ...any)) {
	query("select route from issues where key = $1")
}
