package docs

import "github.com/reearth/ygo/persistence"

// VersionedStore stands in for the document store: ygo's persistence, Dispatch's writers of a
// document's history and a reader of its floor.
type VersionedStore interface {
	persistence.VersionedPersistence
	AppendRoomFlush() error
	AppendUpdatesWithCredit() error
	AppendParkedUpdate() error
	AppendGuardedUpdate() error
	AppendRoomUpdatesTx() error
	AppendUpdateTx() error
	RebuildTx() error
	ReadFloor() int
}

// Service holds the store, as the document service does.
type Service struct {
	persistence VersionedStore
}

// Ledger is a joined transaction's record of its service.
type Ledger struct {
	service *Service
}

// servicePersistenceAdapter is a room's persistence, which ygo calls.
type servicePersistenceAdapter struct {
	store VersionedStore
}

// wrappedStore embeds the store, as a store that wraps it does.
type wrappedStore struct {
	VersionedStore
}

// hooks holds a function of a writer's name in a field.
type hooks struct {
	AppendUpdate func() error
}
