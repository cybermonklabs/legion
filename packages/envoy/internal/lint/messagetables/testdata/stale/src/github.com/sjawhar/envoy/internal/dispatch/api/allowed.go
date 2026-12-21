package api

type tx struct{}

func (tx) Exec(sql string, args ...any) {}

// baseReader reads the comment side now, and its entry of Allowed stands.
func baseReader(t tx) { // want `^messagetables: internal/dispatch/api/allowed\.go: baseReader is an entry of messagetables\.Allowed, and the rule no longer sees it name a message table or a column that names a message: take it off the list$`
	t.Exec("select body from comments where id = $1") // allowed: a comment table
}
