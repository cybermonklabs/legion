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
