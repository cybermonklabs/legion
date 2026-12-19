// Package api holds writers of item rows: the census's own, each allowed, and writers the
// census does not name, each reported.
package api

type server struct{}

// writeCommentPrepared is a method, which the census names by its own name.
func (s *server) writeCommentPrepared(exec func(string, ...any)) {
	exec(`insert into comments (id, issue_key, body) values ($1, $2, $3)`) // allowed: a writer itemwriters.ItemRowWriters names
}

// queueCommentRow writes the comment row through a statement a function literal runs.
func queueCommentRow(queue func(string, ...any)) {
	func() {
		queue(`update comments set body = $2 where id = $1`) // allowed: a function literal is in the function that holds it
	}()
}
