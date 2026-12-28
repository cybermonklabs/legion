package outbox

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"

// writer is another type with a method of a writer's name.
type writer struct{}

// Write writes nothing of the store.
func (writer) Write(batch any) error { return nil }

// plantedStoreWrite is the plant: a writer of the store the register does not list.
func plantedStoreWrite(batch any) error {
	return graphstore.Write(batch) // want `^storewriters: outbox/plant\.go#plantedStoreWrite writes the store \(graphstore\.Write at internal/dispatch/outbox/plant\.go:13\) and the register StoreWriteCallSites does not list it`
}

// passOn hands a writer on as a value.
func passOn() func(any) error {
	return graphstore.Caused // want `^storewriters: outbox/plant\.go#passOn writes the store \(graphstore\.Caused at `
}

// otherWrite calls a method of another type; graphstore.Write in this comment is no call.
func otherWrite(w writer) error {
	return w.Write(nil) // allowed: a method of another type that shares a writer's name
}

// rawInsert writes the store with a statement of its own.
func rawInsert() string {
	return "INSERT INTO\n\t\tgraph_nodes (kind) VALUES ($1)" // want `^storewriters: outbox/plant\.go#rawInsert writes the store with a statement of its own \(insert into graph_nodes at internal/dispatch/outbox/plant\.go:28\): graphstore is the one place that writes graph_nodes and graph_tuples, so the statement moves behind one of its writers \(WriteFunctions\) and the site calls that writer$`
}

// rawUpdate is a statement under the schema's name, outside any function.
var rawUpdate = "update public . graph_tuples set at = now()" // want `^storewriters: outbox/plant\.go#package-level declaration writes the store with a statement of its own \(update public \. graph_tuples at internal/dispatch/outbox/plant\.go:32\): `

// readNodes reads the store, which any package may.
const readNodes = "select kind from graph_nodes" // allowed: a read of the store's tables
