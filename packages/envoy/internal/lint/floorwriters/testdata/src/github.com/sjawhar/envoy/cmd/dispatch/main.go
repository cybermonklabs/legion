// Command dispatch stands in for a command of the module that holds the store.
package main

import "github.com/sjawhar/envoy/internal/dispatch/docs"

// main is the plant in a command: a caller of a writer that no entry names, keyed by its file
// from the module.
func main() {
	_ = (&docs.PgVersioned{}).AppendUpdatesWithCredit() // want `^floorwriters: cmd/dispatch/main\.go#main calls AppendUpdatesWithCredit, a writer of a document's history \(historyWriters\), and floorwriters\.Callers does not name it`
}
