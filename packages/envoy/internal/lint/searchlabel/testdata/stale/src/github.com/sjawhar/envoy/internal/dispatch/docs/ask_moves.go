// Package docs moves an issue's asks.
package docs

type tx struct{}

func (tx) Exec(sql string, args ...any) {}

type askMover struct {
	tx tx
}

// moveRows no longer moves an ask.
func (r *askMover) moveRows() { // want `^searchlabel: internal/dispatch/docs/ask_moves\.go: askMover\.moveRows is an entry of searchlabel\.Allowed, and the rule no longer sees it write a column of searchlabel\.Columns: take it off the list$`
	r.tx.Exec(`update asks set block_id = $2 where id = $1::uuid`, "a", "b") // allowed: a column no label depends on
}
