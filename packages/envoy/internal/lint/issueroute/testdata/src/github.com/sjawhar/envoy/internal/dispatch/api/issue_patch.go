// Package api holds the PATCH of an issue, the one writer of an issue's route, and writes of the
// route beside it, each reported.
package api

// writeIssue builds the PATCH's update from set calls, and names the route in one of them.
func writeIssue(route, title any) {
	set := func(column string, value any) {}
	set("title", title) // allowed: another column
	set("route", route) // allowed: the PATCH's one set("route", ...) call, which issueroute.WriterSetCalls counts
}

// clearRoute writes the route by a statement in the PATCH's own file, which the rule reports as it
// reports any file's: the PATCH names the column through its set call alone.
func clearRoute(exec func(string, ...any)) {
	exec("update issues set route = null where key = $1") // want `^issueroute: a write of an issue's route: "update issues set route = null where key = \$1"`
}
