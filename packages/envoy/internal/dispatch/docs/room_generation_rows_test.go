package docs

import (
	"context"
	"testing"
	"time"

	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// docRoomStateRow is the generation and the head the document's room state row holds. A document
// with no row fails the test: every caller here has one written by the writer it is testing.
func docRoomStateRow(t *testing.T, database *store.Store, artifactID string) (generation, head int64) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select generation, head from doc_room_state where artifact_id = $1
	`, artifactID).Scan(&generation, &head); err != nil {
		t.Fatalf("read the document's room state row: %v", err)
	}
	return generation, head
}

// TestAFirstAppendToADocumentWithNoRowKeepsItsRoomOpen is TD13 (dispatch://INFRA-7423, D2 and D6):
// a document whose history the build before this one wrote has no room state row, so a room that
// loads it records generation 0 (readStoredLog, roomLoad.start). The first append of this build
// writes the row at that same generation, which leaves the room open, and the first replacement -
// a prune - writes generation 1, which closes it and loads it again. A room that loads the empty
// history a history delete leaves records the generation that delete wrote, through LoadRoom's
// empty-history path, and the first append onto that new history leaves that room open too.
func TestAFirstAppendToADocumentWithNoRowKeepsItsRoomOpen(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	bob := model.Actor{Kind: "user", ID: "bob"}

	t.Run("no row, then the first append and the first prune", func(t *testing.T) {
		pair := newSeededProcessPair(t, "Base line.\n")
		pair.taskA.settle, pair.taskB.settle = time.Hour, time.Hour
		// The history as the build before leaves one: its rows stored, and no room state row.
		if _, err := pair.database.Pool.Exec(ctx, `delete from doc_room_state where artifact_id = $1`, pair.artifactID); err != nil {
			t.Fatalf("take the document's room state row out: %v", err)
		}
		alice := pair.openReader(t, pair.serverA, "alice")
		runCatchUps(t, pair.taskA)
		live := pair.taskA.srv.GetDoc(pair.artifactID)
		cursor := pair.taskA.cursorOf(live)
		if cursor == nil {
			t.Fatal("task A holds no cursor for the room it loaded")
		}
		if generation := cursor.historyGeneration(); generation != 0 {
			t.Fatalf("a room loaded with no room state row recorded generation %d, want 0", generation)
		}

		editAsBrowserPeer(t, pair.taskB, pair.artifactID, 2, bob, appendBlocks(t, "Bob appends.\n"))
		waitForLandedAppends(t, pair.taskB, pair.artifactID)
		stored := storedMarkdown(t, pair.database, pair.artifactID)
		if err := alice.WaitForText(peerMarkdown, stored, roomWait(t)); err != nil {
			t.Fatalf("the browser on task A never saw the first append of a document with no row: %v", err)
		}
		head := storedHead(t, pair.database, pair.artifactID)
		if generation, rowHead := docRoomStateRow(t, pair.database, pair.artifactID); generation != 0 || rowHead != head {
			t.Fatalf("the first append left the row (%d, %d), want generation 0 at the stored head %d", generation, rowHead, head)
		}
		select {
		case <-alice.Ended:
			t.Fatal("the browser's socket closed across the first append: the room was closed at its own generation")
		default:
		}
		if pair.taskA.srv.GetDoc(pair.artifactID) != live {
			t.Fatal("task A's room was replaced across the first append of a document with no row")
		}

		// The first replacement raises the generation, and the room closes and loads it again.
		if err := NewPgVersioned(pair.database).PruneAfter(ctx, pair.artifactID, persistence.Version(head-1), nil); err != nil {
			t.Fatalf("prune the document: %v", err)
		}
		if generation, rowHead := docRoomStateRow(t, pair.database, pair.artifactID); generation != 1 || rowHead != head-1 {
			t.Fatalf("the prune left the row (%d, %d), want (1, %d)", generation, rowHead, head-1)
		}
		requireEnds(t, alice, "the browser's socket after its document's first prune")
		pruned := storedMarkdown(t, pair.database, pair.artifactID)
		reconnected := connectPeer(t, pair.serverA.URL, pair.artifactID, "alice")
		if err := reconnected.WaitForText(peerMarkdown, pruned, roomWait(t)); err != nil {
			t.Fatalf("the browser that connected again did not load the pruned history %q (got %q): %v",
				pruned, peerMarkdown(reconnected), err)
		}
	})

	t.Run("the empty history a delete leaves, then an append onto it", func(t *testing.T) {
		pair := newSeededProcessPair(t, "Base line.\n")
		pair.taskA.settle, pair.taskB.settle = time.Hour, time.Hour
		if err := NewPgVersioned(pair.database).Delete(ctx, pair.artifactID); err != nil {
			t.Fatalf("delete the document's stored history: %v", err)
		}
		generation, head := docRoomStateRow(t, pair.database, pair.artifactID)
		if generation != 1 || head != 0 {
			t.Fatalf("the history delete left the row (%d, %d), want (1, 0)", generation, head)
		}
		if err := pair.taskA.warmLiveDocument(ctx, pair.artifactID); err != nil {
			t.Fatalf("load task A's room on the emptied history: %v", err)
		}
		live := pair.taskA.srv.GetDoc(pair.artifactID)
		cursor := pair.taskA.cursorOf(live)
		if cursor == nil {
			t.Fatal("task A holds no cursor for the room it loaded on the emptied history")
		}
		if got := cursor.historyGeneration(); got != generation {
			t.Fatalf("a room loaded on the emptied history recorded generation %d, want the %d the delete wrote", got, generation)
		}

		runCatchUps(t, pair.taskA)
		// The emptied history holds no document, so the append onto it is a whole document's state,
		// as a document's seed is, appended by the other process outside a room of its own.
		seed := newProofHistory(t, 951).write("The first row of the new history.\n")
		if _, err := pair.taskB.persistence.AppendUpdate(ctx, pair.artifactID, seed); err != nil {
			t.Fatalf("append onto the emptied history: %v", err)
		}
		waitFor(t, roomWait(t), "task A's room to take the append onto the emptied history in", func() bool {
			return !roomBehind(t, pair.taskA, pair.artifactID)
		})
		if pair.taskA.srv.GetDoc(pair.artifactID) != live {
			t.Fatal("task A's room was replaced by an append made at the generation it loaded")
		}
		if got, _ := docRoomStateRow(t, pair.database, pair.artifactID); got != generation {
			t.Fatalf("the append after the delete left generation %d, want the %d the delete wrote", got, generation)
		}
	})
}
