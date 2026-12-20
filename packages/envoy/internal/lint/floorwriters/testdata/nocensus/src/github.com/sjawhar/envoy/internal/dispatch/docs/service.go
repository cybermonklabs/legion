// Package docs has lost the census of its store's writers of a document's history.
package docs

// VersionedStore stands in for the document store.
type VersionedStore interface {
	AppendUpdateTx() error
}

// plantedWrite calls a writer, which the rule judges by its own list of writers, census or none.
func plantedWrite(store VersionedStore) error {
	return store.AppendUpdateTx()
}
