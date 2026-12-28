// Package docs writes an issue's route from another package of the module, which is reported as
// any file's is.
package docs

func handBack(exec func(string, ...any)) {
	exec("update issues set route = $2 where key = $1", "A-1", "role:r") // want `^issueroute: a write of an issue's route: `
	set := func(column string, value any) {}
	set("route", "role:r") // want `^issueroute: internal/dispatch/docs/docs\.go names the route column in a set\("route", \.\.\.\) call`

	exec("update \"issues\" set \"route\" = $2 where key = $1", "A-1", "role:r") // want `^issueroute: a write of an issue's route: `
	set("\"route\"", "role:r")                                                   // want `^issueroute: internal/dispatch/docs/docs\.go names the route column in a set\("route", \.\.\.\) call`
}
