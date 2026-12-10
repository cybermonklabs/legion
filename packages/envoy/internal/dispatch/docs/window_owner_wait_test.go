package docs

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheWindowArmWaitsForEachOwnerOutsideItsTransactions holds the owner the block index's window
// arm locks first in each transaction of a write - a document's (windowDocument) and a comment's
// (windowItem) - in another session once the arm's backend queues behind it, under each owner lock
// protocol (requireHeldDocumentRunOutside). A window transaction's deadline (windowWorkTimeout)
// would end its wait before HeldWaitSpan, so the hold lasts RouteHeldWaitSpan, which crosses a full
// store.SessionLockTry. The arm waits on the hold's statement with no transaction older than
// HeldWaitTransactionBound, its wait and its write in different virtualtransactions, and once the
// lock is given back writes the owner's windows and clears its debt.
func TestTheWindowArmWaitsForEachOwnerOutsideItsTransactions(t *testing.T) {
	// Not parallel: every row checks the 2.25 s HeldWaitTransactionBound over a 2.6 s hold.
	for _, protocol := range heldOwnerProtocols {
		t.Run(protocol.name+"/document/windowDocument", func(t *testing.T) {
			requireHeldDocumentRunOutside(t, protocol, storetest.RouteHeldWaitSpan, readyHeldDocumentWindows)
		})
		t.Run(protocol.name+"/comment/windowItem", func(t *testing.T) {
			requireHeldDocumentRunOutside(t, protocol, storetest.RouteHeldWaitSpan, readyHeldItemWindows)
		})
	}
}

// readyHeldDocumentWindows is a document of CORE-1 settled and indexed with its windows owed, and
// the window arm's write of them (windowDocument).
func readyHeldDocumentWindows(t *testing.T) heldDocumentRun {
	t.Helper()
	database, service := blockIndexService(t)
	id := createOwedDocument(t, database, service, "CORE-1", "", "held-windows", "# Notes\n\nA paragraph the held arm windows.\n", "")
	settle(t, database, id)
	indexWithoutWindows(t, service)
	read := func() windowResult {
		return readWindowResult(t, database.Pool, refs.DocumentWindowKind, id, "document_block_versions", "artifact_id", id)
	}
	if before := read(); !before.owed {
		t.Fatalf("the document owes no windows before the arm runs, so this test proves nothing: %+v", before)
	}
	return heldDocumentRun{
		database: database,
		owner:    store.IssueOwner("CORE-1"),
		run: func(ctx context.Context) error {
			budget := windowPrewriteBudget{left: windowPrewriteChunksPerTick}
			written, err := service.windowDocument(ctx, id, &budget)
			if err == nil && !written {
				err = errors.New("windowDocument wrote nothing, want the document's windows")
			}
			return err
		},
		wrote: func(t *testing.T) bool {
			after := read()
			return !after.owed && len(after.rows) > 0
		},
	}
}

// readyHeldItemWindows is a comment of CORE-1 indexed with its windows owed, and the window arm's
// write of them (windowItem).
func readyHeldItemWindows(t *testing.T) heldDocumentRun {
	t.Helper()
	database, service := blockIndexService(t)
	ctx := context.Background()
	kind := refs.ItemComment
	var id string
	if err := database.Pool.QueryRow(ctx, `insert into comments (issue_key, author, body)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'A comment the held arm windows.') returning id::text`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	reconcileBlockIndex(t, service, "")
	_, stateKey, err := kind.ItemTable()
	if err != nil {
		t.Fatal(err)
	}
	state := string(kind) + "_block_state"
	if _, err := database.Pool.Exec(ctx, `update `+state+` set windows_owed_at = now() where `+stateKey+` = $1`, id); err != nil {
		t.Fatal(err)
	}
	read := func() windowResult {
		return readWindowResult(t, database.Pool, kind.WindowKind(), kind.WindowOwnerKey(id), state, stateKey, id)
	}
	if before := read(); !before.owed {
		t.Fatalf("the comment owes no windows before the arm runs, so this test proves nothing: %+v", before)
	}
	return heldDocumentRun{
		database: database,
		owner:    store.IssueOwner("CORE-1"),
		run: func(ctx context.Context) error {
			budget := windowPrewriteBudget{left: windowPrewriteChunksPerTick}
			written, err := service.windowItem(ctx, kind, id, &budget)
			if err == nil && !written {
				err = errors.New("windowItem wrote nothing, want the comment's windows")
			}
			return err
		},
		wrote: func(t *testing.T) bool {
			after := read()
			return !after.owed && len(after.rows) > 0
		},
	}
}
