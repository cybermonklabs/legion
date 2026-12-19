package docs

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/poolguard"
)

// TestTheWindowArmWaitsForEachOwnerOutsideItsTransactions holds the owner the block index's window
// arm locks first in each transaction of a write - a document's (windowDocument) and a comment's
// (windowItem) - in another session for storetest.HeldWaitSpan, past 5 s, once a backend of the
// arm's document service queues behind it, under each owner lock protocol
// (requireHeldWindowsOutside). Every backend of that service waits on the hold's statement with no
// transaction older than HeldWaitTransactionBound, its wait and its write in different
// virtualtransactions, and once the lock is given back the arm writes the owner's windows and clears
// its debt.
func TestTheWindowArmWaitsForEachOwnerOutsideItsTransactions(t *testing.T) {
	// Not parallel: every row checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold.
	for _, protocol := range heldOwnerProtocols {
		t.Run(protocol.name+"/document/windowDocument", func(t *testing.T) {
			requireHeldWindowsOutside(t, protocol, documentWindows)
		})
		t.Run(protocol.name+"/comment/windowItem", func(t *testing.T) {
			requireHeldWindowsOutside(t, protocol, itemWindows)
		})
	}
}

// heldWindowApplication is the application_name of every backend of a held window row's document
// service (storetest.NamedHoldConnections), by which the hold samples each backend its passes run on.
const heldWindowApplication = "dispatch-held-window-test"

// heldWindowDeadlines is how many passes a hold of storetest.HeldWaitSpan can end at their
// deadline (windowWorkTimeout), each pass starting as the one before it ends: a pass past them ends
// so only where the release does not let it in, which fails the row.
const heldWindowDeadlines = int((storetest.HeldWaitSpan + windowWorkTimeout - 1) / windowWorkTimeout)

// requireHeldWindowsOutside readies a window write (ready) on a document service whose every
// backend is named heldWindowApplication, and holds its owner under protocol for
// storetest.HeldWaitSpan once a backend of that service queues behind it
// (storetest.HoldPastTriesNamedAnyWait). A window transaction's deadline (windowWorkTimeout) ends a
// pass's wait before the hold does, as it ends a pass of the arm in production, whose next tick runs
// the pass again; so the call runs the pass again after each answer at its deadline, at most
// heldWindowDeadlines times, on whatever backend the service's pool then hands it (a pass whose
// context ends inside a try has its connection closed). It requires every sample of every such
// backend to show no transaction older than storetest.HeldWaitTransactionBound and a wait on the
// hold's statement alone, the wait and the pass's write after the release in different
// virtualtransactions, and the pass, let in by the release, to write. Each pass runs under a
// tracked context, as its entry point's does.
func requireHeldWindowsOutside(t *testing.T, protocol heldOwnerProtocol, ready func(t *testing.T, database, named *store.Store) heldDocumentRun) {
	t.Helper()
	database := storetest.Open(t)
	pass := ready(t, database, storetest.NamedHoldConnections(t, database, heldWindowApplication))
	lock := protocol.lock(t, database, pass.owner)
	deadlines := 0
	got, samples := storetest.HoldPastTriesNamedAnyWait(t, database, heldWindowApplication, lock, func() error {
		for {
			err := pass.run(poolguard.WithTransactionTracking(context.Background()))
			if !errors.Is(err, context.DeadlineExceeded) || deadlines == heldWindowDeadlines {
				return err
			}
			deadlines++
		}
	})
	samples.RequireOutside(t, lock.Statement)
	t.Logf("passes ended at their deadline (windowWorkTimeout) before the one that wrote: %d", deadlines)
	if got != nil {
		t.Fatalf("the pass after the hold: %v", got)
	}
	if !pass.wrote(t) {
		t.Fatal("the pass answered nil but what it writes is not in the database")
	}
}

// readyHeldDocumentWindows is a document of CORE-1 settled and indexed with its windows owed, and
// the window arm's write of them (windowDocument).
func readyHeldDocumentWindows(t *testing.T) heldDocumentRun {
	t.Helper()
	database := storetest.Open(t)
	return documentWindows(t, database, database)
}

// documentWindows is readyHeldDocumentWindows on database, whose document service runs on service,
// a store of the same database.
func documentWindows(t *testing.T, database, service *store.Store) heldDocumentRun {
	t.Helper()
	documents := blockIndexServiceOn(t, service)
	id := createOwedDocument(t, database, documents, "CORE-1", "", "held-windows", "# Notes\n\nA paragraph the held arm windows.\n", "")
	settle(t, database, id)
	indexWithoutWindows(t, documents)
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
			written, err := documents.windowDocument(ctx, id, &budget)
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
	database := storetest.Open(t)
	return itemWindows(t, database, database)
}

// itemWindows is readyHeldItemWindows on database, whose document service runs on service, a store
// of the same database.
func itemWindows(t *testing.T, database, service *store.Store) heldDocumentRun {
	t.Helper()
	documents := blockIndexServiceOn(t, service)
	ctx := context.Background()
	kind := refs.ItemComment
	var id string
	if err := database.Pool.QueryRow(ctx, `insert into comments (issue_key, author, body)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'A comment the held arm windows.') returning id::text`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	reconcileBlockIndex(t, documents, "")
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
			written, err := documents.windowItem(ctx, kind, id, &budget)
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
