// Package docs holds a census the rule cannot read.
package docs

// VersionedStore stands in for the document store.
type VersionedStore interface {
	AppendUpdateTx() error
}

// plantedWrite calls a writer, which the rule reads no caller of without a census it can read.
func plantedWrite(store VersionedStore) error {
	return store.AppendUpdateTx() // allowed: no census the rule reads
}
