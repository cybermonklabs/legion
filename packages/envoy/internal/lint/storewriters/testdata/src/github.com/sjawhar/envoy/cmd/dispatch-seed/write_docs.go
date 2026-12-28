// Command dispatch-seed seeds a database, each write of the store through its writers.
package main

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"

func main() {}

// writeDocument states a seeded document's nodes.
func writeDocument(batch any) error { return graphstore.Write(batch) } // allowed: a listed site outside internal/dispatch, named from the module

// plantedSeedWrite is a writer of the store outside internal/dispatch the register does not list.
func plantedSeedWrite(batch any) error {
	return graphstore.QueueWrite(batch) // want `^storewriters: cmd/dispatch-seed/write_docs\.go#plantedSeedWrite writes the store \(graphstore\.QueueWrite at cmd/dispatch-seed/write_docs\.go:13\) and the register StoreWriteCallSites does not list it`
}
