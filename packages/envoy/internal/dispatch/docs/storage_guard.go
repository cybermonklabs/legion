package docs

import (
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ErrStorageGuard is a write the storage guard refused: a statement to a document's rows from a
// connection whose declared schema version is below the document's read floor
// (store.StorageGuardRefused), as a process of this release meets once a later release has raised
// the floor and a rollback serves this one. The store's tracer has written its line already; a
// caller tells the refusal apart with errors.Is, and the error still carries the statement's
// *pgconn.PgError.
var ErrStorageGuard = errors.New("the storage guard refused a write to a document whose read floor is above this build's schema version")

// storageGuardError is err marked ErrStorageGuard where a statement of it ended with the guard's
// SQLSTATE, and err as it came otherwise. The writers whose failures reach this package's callers
// pass theirs through it: the ledger's write phase (runQueue, runAfterWrites) and a write outside
// any ledger (write), a room's append (appendRoomTx) and a compaction (compactRoom).
func storageGuardError(err error) error {
	if !store.ReadSQLState(err).Is(store.StorageGuardRefused) || errors.Is(err, ErrStorageGuard) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrStorageGuard, err)
}
