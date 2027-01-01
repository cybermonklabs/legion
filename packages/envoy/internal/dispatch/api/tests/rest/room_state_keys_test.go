//go:build testhooks

package rest_test

import (
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func requireRoomStateKeys(t *testing.T, database *store.Store, what, artifactID, want string) {
	t.Helper()
	var held string
	if err := database.Pool.QueryRow(testwait.Context(t), `select concat_ws(' ', coalesce(project_key, '-'), coalesce(owner_key, '-'), removed)
		from doc_room_state where artifact_id = $1`, artifactID).Scan(&held); err != nil {
		t.Fatalf("%s: read the keys of the room state row: %v", what, err)
	}
	if held != want {
		t.Errorf("%s: the room state row holds %q, want %q", what, held, want)
	}
}

func fillRoomStateKeys(t *testing.T, database *store.Store) (unsourced int64) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := database.FillKeys(ctx, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("fill the keys: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `select unsourced from key_fills where table_name = 'doc_room_state' and done_at is not null`).Scan(&unsourced); err != nil {
		t.Fatalf("read the ended fill of doc_room_state: %v", err)
	}
	return unsourced
}

// TestTheRoomStateOfARemovedDocumentKeepsTheDocumentsKeys: the row outlives its document, and nothing else says afterwards
// whose document it was. The key fill leaves such a row as it is and does not count it as one without its source.
func TestTheRoomStateOfARemovedDocumentKeepsTheDocumentsKeys(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Documents that are removed", "# Spec\n")
	first, standing := apitest.EmptyDocument(t, handler, issue.Key, "no-row.md"), apitest.EmptyDocument(t, handler, issue.Key, "standing-row.md")
	clearRoomState(t, database, first.ID)
	standRoomState(t, testwait.Context(t), database, standing.ID)
	removed := map[string]string{"a document without a row": first.ID, "a document with a row": standing.ID}
	for what, id := range removed {
		apitest.RemovedDocument(t, handler, id)
		requireRoomStateKeys(t, database, what, id, "TEST - t")
	}
	if unsourced := fillRoomStateKeys(t, database); unsourced != 0 {
		t.Errorf("the fill counts %d room state rows without their source, want none", unsourced)
	}
	for what, id := range removed {
		requireRoomStateKeys(t, database, what+" after the fill", id, "TEST - t")
	}
}

// TestARoomStateRowThatIsWrittenAfterItsDocumentHasGoneIsClosed is the control of the order in removeArtifact, and what a
// server of the build before leaves behind: no keys can be read any more, so the row is closed and counted.
func TestARoomStateRowThatIsWrittenAfterItsDocumentHasGoneIsClosed(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A document that goes first", "# Spec\n")
	ctx := testwait.Context(t)
	const document = "9f500000-0000-4000-8000-000000000001"
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			values ($1, $2, 'TEST', 'goes-first', 'goes-first.md', 'doc', '{"kind":"user","id":"alice"}')`, document, issue.Key); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from artifacts where id = $1`, document); err != nil {
			return err
		}
		_, err := docs.AnnounceDocumentRemoved(ctx, tx, document)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	requireRoomStateKeys(t, database, "a row written after the delete", document, store.NobodyTarget+" - t")
	if unsourced := fillRoomStateKeys(t, database); unsourced != 1 {
		t.Errorf("the fill counts %d room state rows without their source, want the one", unsourced)
	}
}
