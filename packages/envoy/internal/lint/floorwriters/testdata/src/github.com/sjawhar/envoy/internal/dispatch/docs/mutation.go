package docs

import (
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/other"
)

// recordLiveOperation is a listed floor writer through AppendUpdateTx, which now also calls a
// writer its entry does not name, and raises no floor, which its other entry names.
func (s *Service) recordLiveOperation() error { // want `^floorwriters: floorwriters\.Callers names docs/mutation\.go#Service\.recordLiveOperation calling RaiseReadFloorTx, which it calls nowhere`
	if err := s.persistence.AppendUpdateTx(); err != nil { // allowed: the writer its entry names
		return err
	}
	return s.persistence.AppendGuardedUpdate() // want `^floorwriters: docs/mutation\.go#Service\.recordLiveOperation calls AppendGuardedUpdate, a writer of a document's history \(historyWriters\), and floorwriters\.Callers does not name it: classify the call as a floor writer, a floor writer's step, a stored-content carrier, a delegation, a repair or a test-only injection, with why it stores the document's read floor first or needs none$`
}

// SeedText is a listed floor writer, which raises no floor its other entry names.
func (s *Service) SeedText() error { // want `^floorwriters: floorwriters\.Callers names docs/mutation\.go#Service\.SeedText calling RaiseReadFloorTx, which it calls nowhere`
	return s.persistence.AppendUpdateTx() // allowed: a listed floor writer
}

// plantedWrite is the plant: a caller of a writer that no entry names.
func (s *Service) plantedWrite() error {
	return s.persistence.AppendParkedUpdate() // want `^floorwriters: docs/mutation\.go#Service\.plantedWrite calls AppendParkedUpdate, a writer of a document's history \(historyWriters\), and floorwriters\.Callers does not name it`
}

// throughAWrapper calls a writer the wrapper's embedded store promotes.
func throughAWrapper(store wrappedStore) error {
	return store.AppendUpdateTx() // want `^floorwriters: docs/mutation\.go#throughAWrapper calls AppendUpdateTx, a writer of a document's history`
}

// throughYgo calls ygo's prune through its own interface.
func throughYgo(store persistence.VersionedPersistence) error {
	if err := store.Load(); err != nil { // allowed: ygo's load stores nothing
		return err
	}
	return store.PruneAfter() // want `^floorwriters: docs/mutation\.go#throughYgo calls PruneAfter, a writer of a document's history`
}

// passesTheWriterOn hands a writer on as a method value.
func (s *Service) passesTheWriterOn() func() error {
	return s.persistence.RebuildTx // want `^floorwriters: docs/mutation\.go#Service\.passesTheWriterOn calls RebuildTx, a writer of a document's history`
}

// appendByExpression names a writer by a method expression outside every function.
var appendByExpression = (*PgVersioned).AppendUpdatesWithCredit // want `^floorwriters: docs/mutation\.go#a package-level declaration calls AppendUpdatesWithCredit, a writer of a document's history`

// elsewhere calls what only shares a writer's name: a method of another package's type, a
// function of another package, a field of a function and a function of this package. A comment
// that spells s.persistence.AppendUpdateTx() is no call either.
func elsewhere(store other.Store, fields hooks) error {
	if err := store.AppendUpdate(); err != nil { // allowed: a method of another package's type
		return err
	}
	if err := other.AppendUpdate(); err != nil { // allowed: a function of another package
		return err
	}
	if err := fields.AppendUpdate(); err != nil { // allowed: a field, no method
		return err
	}
	return AppendRoomFlush() // allowed: a function of this package
}

// AppendRoomFlush is a function of a writer's name, no method.
func AppendRoomFlush() error { return nil }
