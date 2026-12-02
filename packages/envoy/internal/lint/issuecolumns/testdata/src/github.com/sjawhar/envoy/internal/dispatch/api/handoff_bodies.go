package api

import (
	"regexp"

	"github.com/jackc/pgx/v5"
)

// readHandoffBodies is the plant: its first statement closes the issue past R26's guard.
func readHandoffBodies(exec func(string, ...any), key string) {
	exec("update issues set status = 'done' where key = $1", key) // want `^issuecolumns: internal/dispatch/api/handoff_bodies\.go writes an issue's status, labels or parent \("update issues set status = 'done' where key = \$1"\) outside the writers issuecolumns\.Writers names\. Make the writer call refuseIssueWritePlan before its first write`
	exec("select body from handoffs where issue_key = $1", key)   // allowed: a read
}

// planted holds the deleted control's writer of each shape the rule reads, each reported once.
func planted(exec func(string, ...any), tx pgx.Conn, columns []string, key, status, labels, parent, title, placeholder string) {
	exec("UPDATE issues SET status = $2 WHERE key = $1", key, status)                               // want `^issuecolumns: internal/dispatch/api/handoff_bodies\.go writes an issue's status, labels or parent \("update issues set status = \$2 where key = \$1"\)`
	exec("update issues as i set title = $3, labels = $2 where i.key = $1", key, labels, title)     // want `^issuecolumns: .* writes an issue's status, labels or parent`
	exec("update only public.issues set parent_key = $2 where key = $1", key, parent)               // want `^issuecolumns: .* writes an issue's status, labels or parent`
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

// quiet holds the deleted control's code that writes none of the three columns.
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
