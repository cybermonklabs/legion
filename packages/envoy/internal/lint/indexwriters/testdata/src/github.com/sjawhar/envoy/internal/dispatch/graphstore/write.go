// Package graphstore is the store's writers, which the passes of docs write through.
package graphstore

// Batch is a write's batch, whose method of a writer's name is no writer.
type Batch struct{}

// Write queues the batch.
func (b *Batch) Write() {}

// Write writes nodes and tuples.
func Write() {}

// WriteArms splices the store's arms into a statement.
func WriteArms() string { return "" }

// QueueCaused moves a write onto its cause.
func QueueCaused() {}

// StatementTime reads the time a write is dated with: a function of the package that
// graphstoretest.WriteFunctions does not list.
func StatementTime() {}

// queueNodes is a listed pass of the store's own package that writes by a statement of its own.
func queueNodes(exec func(string, ...any)) {
	exec(`insert into graph_nodes (kind, id) values ($1, $2)`) // allowed: a listed pass
}

// nodeMove and keptCauseNodeMove are a listed pass of the store's own package: two names declared
// with one value, keyed by both.
var nodeMove, keptCauseNodeMove = func() (string, string) {
	return `update graph_nodes set state = $2 where id = $1`, `insert into graph_tuples (kind) values ($1)` // allowed: a listed pass, keyed by both its names
}()

// plantedNodeMove is a statement of the store's own package that the register does not name.
func plantedNodeMove(exec func(string, ...any)) {
	exec(`update graph_nodes set state = $2 where id = $1`) // want `^indexwriters: graphstore/write\.go#plantedNodeMove writes "update graph_nodes" and is in no register of the index passes \(indexwriters\.IndexPasses\); it reads neither side of a projection`
}
