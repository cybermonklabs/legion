// Package docs moves an issue's asks.
package docs

type tx struct{}

func (tx) Exec(sql string, args ...any) {}

type askMover struct {
	tx tx
}

// moveRows points an ask at its block in the spec of its own issue.
func (r *askMover) moveRows() {
	r.tx.Exec(`update asks set block_id = $2, block_artifact_id = $3::uuid where id = $1::uuid`, "a", "b", "c") // allowed: an entry of Allowed
}

// moveOther moves an ask in the same file, outside the allowed method.
func (r *askMover) moveOther() {
	r.tx.Exec(`update asks set issue_key = $2 where id = $1`, "a", "B-1") // want `^searchlabel: internal/dispatch/docs/ask_moves\.go: askMover\.moveOther moves an item `
}
