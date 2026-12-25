package api

import (
	"regexp"

	"github.com/jackc/pgx/v5"
)

// readHandoffBodies is the plant: its first statement closes the issue past R24's check.
func readHandoffBodies(exec func(string, ...any), key string) {
	exec("update issues set status = 'done' where key = $1", key) // want `^issuecolumns: internal/dispatch/api/handoff_bodies\.go writes an issue's status, labels or parent \("update issues set status = 'done' where key = \$1"\) outside the writers issuecolumns\.Writers names\. Make the writer call parentStatusConflictOf before its first write, so that R24 judges it`
	exec("select body from handoffs where issue_key = $1", key)   // allowed: a read
}

// planted holds a writer of each shape the rule reads, each reported once.
func planted(exec func(string, ...any), tx pgx.Conn, columns []string, key, status, labels, parent, title, placeholder string) {
	exec("UPDATE issues SET status = $2 WHERE key = $1", key, status)                               // want `^issuecolumns: internal/dispatch/api/handoff_bodies\.go writes an issue's status, labels or parent \("update issues set status = \$2 where key = \$1"\)`
	exec("update issues as i set title = $3, labels = $2 where i.key = $1", key, labels, title)     // want `^issuecolumns: .* writes an issue's status, labels or parent`
	exec("update only public.issues set parent_key = $2 where key = $1", key, parent)               // want `^issuecolumns: .* writes an issue's status, labels or parent`
	exec("update \"issues\" set status = $2 where key = $1", key, status)                           // want `^issuecolumns: .* writes an issue's status, labels or parent`
	exec("insert into issues (key, project_key, parent_key) values ($1, $2, $3)", key, "A", parent) // want `^issuecolumns: .* writes an issue's status, labels or parent`
	exec("COPY issues (key, labels) FROM STDIN")                                                    // want `^issuecolumns: .* writes an issue's status, labels or parent`
	tx.CopyFrom(nil, pgx.Identifier{"issues"}, []string{"key", "status"}, nil)                      // want `^issuecolumns: .* writes an issue's status, labels or parent \(a CopyFrom into issues\)`
	tx.CopyFrom(nil, pgx.Identifier{"public", "issues"}, columns, nil)                              // want `^issuecolumns: .* writes an issue's status, labels or parent \(a CopyFrom into issues\)`
	set := func(column string, value any) {}
	set("parent_key", parent) // want `^issuecolumns: .* writes an issue's status, labels or parent \(set\("parent_key", \.\.\.\)\)`
	var sets []string
	sets = append(sets, "labels = "+placeholder) // want `^issuecolumns: .* writes an issue's status, labels or parent \("labels = "\)`
	_ = sets
}

// quiet holds code that writes none of the three columns.
func quiet(exec func(string, ...any), tx pgx.Conn, get func(string), key, session, login, kind, target, title string) {
	exec("update issues set claimed_by = $2 where key = $1", key, session)                               // allowed: another column
	exec("select status, labels, parent_key from issues where key = $1", key)                            // allowed: a read of the three
	exec("update request_keys set status = $4 where login = $1", login)                                  // allowed: another table's status
	exec("insert into issue_links (issue_key, kind, target_key) values ($1, $2, $3)", key, kind, target) // allowed: another table
	tx.CopyFrom(nil, pgx.Identifier{"issue_links"}, []string{"issue_key", "status"}, nil)                // allowed: a CopyFrom into another table
	tx.CopyFrom(nil, pgx.Identifier{"issues"}, []string{"key", "title"}, nil)                            // allowed: a CopyFrom into issues of other columns
	set := func(column string, value any) {}
	set("title", title)                             // allowed: another column
	get("/api/v1/issues?status=todo&labels=legion") // allowed: a query string, no assignment
}

// statusWrite is the rule's own pattern, its words apart by \s+.
var statusWrite = regexp.MustCompile(`\bupdate\s+issues\s+set\b[^;]*\bstatus\s?=`) // allowed: the pattern folds to no write of the three

// moved holds a writer of each shape that changes an existing issue's key or project_key, each
// reported once, and their look-alikes that change neither.
func moved(exec func(string, ...any), key, project, title, target string) {
	exec("update issues set project_key = $2 where key = $1", key, project)                                                                                          // want `^issuecolumns: internal/dispatch/api/handoff_bodies\.go changes an existing issue's key or project_key \("update issues set project_key = \$2 where key = \$1"\)\. An issue's key is its project's key`
	exec("UPDATE public.issues AS i SET title = $3, key = $2 WHERE i.key = $1", key, target, title)                                                                  // want `^issuecolumns: .* changes an existing issue's key or project_key`
	exec("insert into issues (key, project_key, title) values ($1, $2, $3) on conflict (key) do update set project_key = excluded.project_key", key, project, title) // want `^issuecolumns: .* changes an existing issue's key or project_key`
	exec("update issues set title = (select d.title from drafts d where d.key = $1), project_key = $2 where key = $1", key, project)                                 // want `^issuecolumns: .* changes an existing issue's key or project_key`
	exec("update issues set (title, project_key) = ($2, $3) where key = $1", key, title, project)                                                                    // want `^issuecolumns: .* changes an existing issue's key or project_key`
	exec("update issues set /* move */ project_key = $2 where key = $1", key, project)                                                                               // want `^issuecolumns: .* changes an existing issue's key or project_key`
	exec("update issues set -- move it\n\tproject_key = $2 where key = $1", key, project)                                                                            // want `^issuecolumns: .* changes an existing issue's key or project_key`
	exec("update \"issues\" set key = $2 where key = $1", key, target)                                                                                               // want `^issuecolumns: .* changes an existing issue's key or project_key`
	exec("UPDATE ISSUES SET PROJECT_KEY = $2 WHERE KEY = $1", key, project)                                                                                          // want `^issuecolumns: .* changes an existing issue's key or project_key`
	set := func(column string, value any) {}
	set("project_key", project)                                                                                                                          // want `^issuecolumns: .* changes an existing issue's key or project_key \(set\("project_key", \.\.\.\)\)`
	set("key", target)                                                                                                                                   // want `^issuecolumns: .* changes an existing issue's key or project_key \(set\("key", \.\.\.\)\)`
	set("PROJECT_KEY", project)                                                                                                                          // want `^issuecolumns: .* changes an existing issue's key or project_key \(set\("PROJECT_KEY", \.\.\.\)\)`
	set("\"project_key\"", project)                                                                                                                      // want `^issuecolumns: .* changes an existing issue's key or project_key \(set\("\\"project_key\\"", \.\.\.\)\)`
	exec("update issues set title = $$/*$$, project_key = $1 where key = $2", project, key)                                                              // want `^issuecolumns: .* changes an existing issue's key or project_key`
	exec("update issues set title = $t$ /* $t$, project_key = $1 where key = $2", project, key)                                                          // want `^issuecolumns: .* changes an existing issue's key or project_key`
	exec("update issues set title = E'it\\'s /*', project_key = $1 where key = $2", project, key)                                                        // want `^issuecolumns: .* changes an existing issue's key or project_key`
	exec("update issues as \"i\" set project_key = $1 where \"i\".key = $2", project, key)                                                               // want `^issuecolumns: .* changes an existing issue's key or project_key`
	set("title", title)                                                                                                                                  // allowed: another column
	exec("update issues set title = $2 where key = $1", key, title)                                                                                      // allowed: the key only picks the row
	exec("update issues set title = (select d.title from drafts d where d.key = $1) where key = $1", key)                                                // allowed: a subquery's key
	exec("update issue_links set issue_key = $2 where issue_key = $1", key, target)                                                                      // allowed: another table's key
	exec("insert into issues (key, project_key, title) values ($1, $2, $3) on conflict (key) do update set title = excluded.title", key, project, title) // allowed: a new issue's key and project
	exec("update issues set (title, rank) = ($2, $3) where key = $1", key, title, target)                                                                // allowed: a row form of other columns
	exec("update issues set title = $2 /* , key = $3 */ where key = $1", key, title, target)                                                             // allowed: a comment's look-alike
	exec("update issues set title = '-- , key = 1' where key = $1", key)                                                                                 // allowed: a string's look-alike
	exec("update issues set title = $$, project_key = 1$$ where key = $1", key)                                                                          // allowed: a dollar string's look-alike
	exec("update issues set title = E'it\\', project_key = 1' where key = $1", key)                                                                      // allowed: an escape string's look-alike
}
// testerProbe holds the INFRA-7548 tester's throwaway rows (never merged): each writes key, project_key or status.
func testerProbe(exec func(string, ...any), key, project, status, target string) {
	exec("update issues set title = $$/*$$, project_key = $1", project)                             // want `^issuecolumns: .* changes an existing issue's key or project_key`
	exec("update issues set title = E'it\\'s', project_key = $2 where key = $1", key, project)     // want `^issuecolumns: .* changes an existing issue's key or project_key`
	exec("update issues as \"i\" set key = $2 where \"i\".key = $1", key, target)                  // want `^issuecolumns: .* changes an existing issue's key or project_key`
	exec("update \"issues\" set status = $2 where key = $1", key, status)                          // want `^issuecolumns: .* writes an issue's status, labels or parent`
	set := func(column string, value any) {}
	set("\"project_key\"", project) // want `^issuecolumns: .* changes an existing issue's key or project_key`
}
