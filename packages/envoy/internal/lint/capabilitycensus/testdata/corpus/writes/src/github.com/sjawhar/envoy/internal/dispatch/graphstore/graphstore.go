// Package graphstore stands in for the graph store, whose writers (graphstoretest.WriteFunctions)
// the summary records at each call as a StoreWrites site.
package graphstore

// Batch is a write phase's batch, which a queued write joins.
type Batch struct {
	nodes []string
}

// QueueWrite queues the write of nodes on batch.
func QueueWrite(batch *Batch, nodes []string) {
	batch.nodes = append(batch.nodes, nodes...)
}
