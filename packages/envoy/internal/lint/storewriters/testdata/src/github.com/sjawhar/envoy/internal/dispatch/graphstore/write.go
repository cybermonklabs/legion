// Package graphstore writes graph_nodes and graph_tuples, and is the one place that does.
package graphstore

// nodeInsert is the store's own statement.
const nodeInsert = `insert into graph_nodes (kind, id) values ($1, $2)` // allowed: the store's own package writes its tables

// QueueWrite queues a write.
func QueueWrite(batch any) error { return nil }

// QueueCaused queues a cause.
func QueueCaused(batch any) error { return nil }

// QueueNodes queues nodes.
func QueueNodes(batch any) error { return nil }

// WriteArms writes arms.
func WriteArms(batch any) error { return nil }

// Write runs QueueWrite in a batch of its own.
func Write(batch any) error {
	return QueueWrite(batch) // allowed: a listed site of the store's own package, its writer named bare
}

// Caused runs QueueCaused in a batch of its own.
func Caused(batch any) error {
	return QueueCaused(batch) // allowed: a listed site
}

// WriteState runs one Write of the nodes whose state it moves.
func WriteState(batch any) error {
	return Write(batch) // allowed: a listed site
}

// plantedWrite is a writer of the store's own package the register does not list.
func plantedWrite(batch any) error {
	return WriteArms(batch) // want `^storewriters: graphstore/write\.go#plantedWrite writes the store \(graphstore\.WriteArms at internal/dispatch/graphstore/write\.go:36\) and graphstoretest\.StoreWriteCallSites does not list it: a new writer of graph_nodes and graph_tuples takes the lock order written on api/inbox_read\.go's markInboxReadThreads, so a test of its own package drives its steps and then the site is listed in internal/dispatch/graphstore/graphstoretest/sites\.go beside that test$`
}

// defaultWriter passes a writer on as a value outside any function.
var defaultWriter = Write // want `^storewriters: graphstore/write\.go#package-level declaration writes the store \(graphstore\.Write at `
