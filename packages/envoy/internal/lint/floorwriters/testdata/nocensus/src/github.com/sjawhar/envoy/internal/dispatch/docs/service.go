// Package docs has lost the census of its store's writers of a document's history.
package docs // want `^floorwriters: no test file of package docs declares historyWriters with a value, so nothing names the writers of a document's history whose callers floorwriters\.Callers classifies$`

// VersionedStore stands in for the document store.
type VersionedStore interface {
	AppendUpdateTx() error
}

// plantedWrite calls a writer, which the rule reads no caller of without a census.
func plantedWrite(store VersionedStore) error {
	return store.AppendUpdateTx() // allowed: no census, so the rule reads no caller
}
