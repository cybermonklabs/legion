// Package docs restores an issue's asks.
package docs

type tx struct{}

func (tx) Exec(sql string, args ...any) {}

type issueRestore struct {
	tx tx
}

// moveRows points a restored ask at its block in the spec of its own issue.
func (r *issueRestore) moveRows() {
	r.tx.Exec(`update asks set block_id = $2, block_artifact_id = $3::uuid where id = $1::uuid`, "a", "b", "c") // allowed: an entry of Allowed
	r.tx.Exec(`update artifacts set slug = $2 where id = $1::uuid`, "a", "b")                                   // want `^searchlabel: internal/dispatch/docs/decision_restore\.go: issueRestore\.moveRows gives a document another address: `
}

// moveOther moves an ask in the same file, outside the allowed method.
func (r *issueRestore) moveOther() {
	r.tx.Exec(`update asks set issue_key = $2 where id = $1`, "a", "B-1") // want `^searchlabel: internal/dispatch/docs/decision_restore\.go: issueRestore\.moveOther moves an item `
}
