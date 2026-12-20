// Package other is neither the Dispatch tree nor a command.
package other

// Write writes a projected table outside the tree the rule reads.
func Write(exec func(string, ...any)) {
	exec(`insert into comments (id) values ($1)`) // allowed: a package outside internal/dispatch and cmd
}
