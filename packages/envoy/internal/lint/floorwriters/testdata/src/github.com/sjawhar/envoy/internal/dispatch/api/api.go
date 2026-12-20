// Package api stands in for a package of internal/dispatch outside docs that holds the store.
package api

import "github.com/sjawhar/envoy/internal/dispatch/docs"

// plantedAPIWrite is the plant outside docs: a caller of a writer that no entry names.
func plantedAPIWrite(store docs.VersionedStore) error {
	if floor := store.ReadFloor(); floor > 0 { // allowed: a reader
		return nil
	}
	return store.AppendUpdateTx() // want `^floorwriters: api/api\.go#plantedAPIWrite calls AppendUpdateTx, a writer of a document's history \(historyWriters\), and floorwriters\.Callers does not name it`
}
