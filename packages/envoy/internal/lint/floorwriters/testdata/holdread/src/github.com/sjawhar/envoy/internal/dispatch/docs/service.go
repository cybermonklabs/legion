package docs

// VersionedStore stands in for the document store: a writer of a document's history and the raise
// of its read floor in a write's own transaction.
type VersionedStore interface {
	AppendUpdateTx() error
	RaiseReadFloorTx() error
}

// Service holds the store, as the document service does.
type Service struct {
	persistence VersionedStore
}
