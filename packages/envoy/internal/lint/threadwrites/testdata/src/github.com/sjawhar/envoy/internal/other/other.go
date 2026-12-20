// Package other is outside internal/dispatch and cmd/dispatch-seed.
package other

// writeComment inserts a comment.
func writeComment() string { return "insert into comments (id) values ($1)" } // allowed: outside the directories the rule reads
