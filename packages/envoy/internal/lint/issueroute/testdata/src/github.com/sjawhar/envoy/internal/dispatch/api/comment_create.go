package api

import "regexp"

// lockCommentOwner is the plant: an update of the route for the select of the owner.
func lockCommentOwner(query func(string, ...any)) {
	query(`update issues set route = route where key = $1 returning route`, "A-1") // want `^issueroute: a write of an issue's route: "update issues set route = route where key = \$1 returning route"\. Only the PATCH of an issue writes it on a running server, through its one set\("route", \.\.\.\) call\. Append an event of the issue in the same transaction`
}

// move is the planted Go writer: an update over several lines, in any case,
// and a set("route", ...) call outside the PATCH.
func move(exec func(string, ...any), key string) {
	exec(
		"\n\t\tUPDATE issues\n\t\t   SET route = $2, updated_at = now()\n\t\t WHERE key = $1", // want `^issueroute: a write of an issue's route: " update issues set route = \$2, updated_at = now\(\) where key = \$1"`
		key, "session:s1")
	set := func(column string, value any) {}
	set("route", "session:s1") // want `^issueroute: internal/dispatch/api/comment_create\.go names the route column in a set\("route", \.\.\.\) call; only internal/dispatch/api/issue_patch\.go may write it`
}

// shapes holds statements that write the route, each reported, and those
// that write no route.
func shapes(exec func(string, ...any)) {
	exec("insert into issues (key, project_key, route) values ('A-1', 'A', 'session:s1');")     // want `^issueroute: a write of an issue's route`
	exec("COPY issues (key, route) FROM STDIN;")                                                // want `^issueroute: a write of an issue's route`
	exec("update issues i set title = 'x', route = 'role:r' where i.key = 'A-1';")              // want `^issueroute: a write of an issue's route`
	exec("update issues as i set route = $2 where i.key = $1;")                                 // want `^issueroute: a write of an issue's route`
	exec("update only issues set route = $2 where key = $1;")                                   // want `^issueroute: a write of an issue's route`
	exec("update public.issues set route = $2 where key = $1;")                                 // want `^issueroute: a write of an issue's route`
	exec("update issues set title = $2 where key = $1;")                                        // allowed: another column
	exec("select route from issues where key = $1;")                                            // allowed: a read of the route
	exec("update issues set claimed_by = $2 where key = $1; select route from issues;")         // allowed: the route is read after another statement
	exec("insert into issue_links (issue_key, route) values ($1, $2)")                          // allowed: another table
	exec("update issues set title = $2 where key = $1 returning " + routeColumn + " = $3")      // want `^issueroute: a write of an issue's route`
	exec("update issues set " + columnOf("route") + " = $2 where key = $1")                     // want `^issueroute: a write of an issue's route`
	exec(`update issues set route_changed_at = now() where key = $1`)                           // allowed: another column whose name starts the same way
	exec(`update issues set labels = $2 where key = $1 and project_key in (select key from p)`) // allowed: another column
}

// routeColumn is the route column, which a statement above is built on.
const routeColumn = "route"

func columnOf(name string) string { return name }

// patchBuilder sets a column through a method of its own, which is no call the rule reads.
type patchBuilder struct{}

func (patchBuilder) set(column string, value any) {}

func viaBuilder(builder patchBuilder) {
	builder.set("route", "session:s1") // allowed: a method named set is no call of a function named set
}

// routeWritePattern is the rule's own pattern, its words apart by \s+.
var routeWritePattern = regexp.MustCompile(`\bupdate\s+issues\s+set\b[^;]*\broute\s?=`) // allowed: the pattern folds to no write of the route
