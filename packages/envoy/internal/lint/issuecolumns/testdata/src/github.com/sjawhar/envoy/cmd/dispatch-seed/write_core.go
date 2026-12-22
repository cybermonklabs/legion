// Command dispatch-seed fills an empty database, the writer issuecolumns.Writers names by its
// directory.
package main

import "github.com/jackc/pgx/v5"

func writeIssues(tx pgx.Conn, rows any) {
	tx.CopyFrom(nil, pgx.Identifier{"issues"}, []string{"key", "status", "labels", "parent_key"}, rows) // allowed: every file of cmd/dispatch-seed is the seeding tool's writer
}

func main() {}
