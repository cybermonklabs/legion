package docs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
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

// storedUpdatesInOrder is the document's stored updates in version order: what a writer that
// continues the stored history rather than replacing it opens its own document from
// (newProofHistory's from), so each update it appends carries the stored document from the state
// the stored rows fold to.
func storedUpdatesInOrder(t *testing.T, database *store.Store, artifactID string) [][]byte {
	t.Helper()
	rows, err := database.Pool.Query(testwait.Context(t), `
		select update from doc_updates where artifact_id = $1 order by version
	`, artifactID)
	if err != nil {
		t.Fatalf("read the document's stored updates: %v", err)
	}
	updates, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatalf("collect the document's stored updates: %v", err)
	}
	return updates
}

// pruneAsTheBuildBefore prunes artifactID's stored history down to target with the statements the
// build before this one runs (PruneAfter's two transactions as they stood at 8539e44): the
// checkpoint committed first, then the delete of the rows above it and the delete of the
// checkpoint. It writes no doc_room_state row, which is the point of it - a history the build
// before replaced leaves the row where it was, and only the bounds tell such a replacement apart.
// It sends neither announcement: the room sync of the process under test is not running while
// this runs, so a notification would reach nobody, and what carries the verdict here is the
// sweep's own read.
func pruneAsTheBuildBefore(t *testing.T, database *store.Store, artifactID string, target int64) {
	t.Helper()
	ctx := testwait.Context(t)
	checkpoint := []struct {
		what      string
		statement string
		args      []any
	}{{
		what: "checkpoint the build before's prune",
		statement: `
			insert into doc_checkpoints (artifact_id, ceiling, state) values ($1, $2, null)
			on conflict (artifact_id) do update set ceiling = excluded.ceiling, state = excluded.state`,
		args: []any{artifactID, target},
	}}
	finish := []struct {
		what      string
		statement string
		args      []any
	}{{
		what:      "delete the updates the build before's prune takes out",
		statement: `delete from doc_updates where artifact_id = $1 and version > $2`,
		args:      []any{artifactID, target},
	}, {
		what:      "clear the build before's prune checkpoint",
		statement: `delete from doc_checkpoints where artifact_id = $1`,
		args:      []any{artifactID},
	}}
	for _, steps := range [][]struct {
		what      string
		statement string
		args      []any
	}{checkpoint, finish} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the build before's prune: %v", err)
		}
		if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("lock the document for the build before's prune: %v", err)
		}
		for _, step := range steps {
			if _, err := tx.Exec(ctx, step.statement, step.args...); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("%s: %v", step.what, err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the build before's prune: %v", err)
		}
	}
}

// TestARoomReloadsWhenItsDocumentsGenerationRises:
// process A holds a room it loaded at cursor V and history generation 0, with a browser on it,
// and A's room sync is not running while process B changes the stored history - so both the
// announcements and every sweep are missed, and nothing has decided anything when B is done.
// Then A's room sync starts (runCatchUps), and its first sweep makes the follower's real
// decision on what it reads.
//
// Each replacement row ends the same way: A's first instance closes, which ends its browser's
// socket, and a browser connecting to A then reads the stored text and nothing of the branch the
// replacement took out. Four of the rows - a prune that regrew past the room's cursor, one that
// regrew to it, a rebuild whose seed stands at the cursor, and a delete whose appends reuse the
// cursor's versions - leave bounds the room could be caught up from, so only the generation the
// replacing transaction raised tells them apart; `same generation, higher head` is the control
// inside the test, where the room stays open and takes the stored rows in; and `the build before's
// prune` replaces the history with that build's own statements, writing no row, where the bounds
// rule that stands beside the generation is what closes the room.
func TestARoomReloadsWhenItsDocumentsGenerationRises(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)

	const (
		baseText     = "Base line.\n"
		branchText   = "Base line.\n\nObsolete branch.\n"
		obsoleteMark = "Obsolete branch."
	)

	// setupBehind leaves process A holding a resident room at (generation 0, head V) that renders
	// branchText, with alice's browser on it and no room sync running, and returns that instance
	// and V.
	setupBehind := func(t *testing.T) (processPair, *docstest.Peer, *crdt.Doc, int64) {
		t.Helper()
		pair := newSeededProcessPair(t, baseText)
		pair.taskA.settle, pair.taskB.settle = time.Hour, time.Hour
		// The branch the replacements below take out from under A's room, appended before A loads.
		writer := newProofHistory(t, 980, storedUpdatesInOrder(t, pair.database, pair.artifactID)...)
		appendUpdates(t, NewPgVersioned(pair.database), pair.artifactID, writer.write(branchText))
		V := storedHead(t, pair.database, pair.artifactID)
		if generation, head := docRoomStateRow(t, pair.database, pair.artifactID); generation != 0 || head != V {
			t.Fatalf("the seeded history left the row (%d, %d), want (0, %d)", generation, head, V)
		}

		alice := pair.openReader(t, pair.serverA, "alice")
		first := pair.taskA.srv.GetDoc(pair.artifactID)
		if first == nil {
			t.Fatal("process A holds no room after its browser connected")
		}
		cursor := pair.taskA.cursorOf(first)
		if cursor == nil {
			t.Fatal("process A's room lists no cursor")
		}
		if through := cursor.heldThrough(); through != V {
			t.Fatalf("process A's room stands at %d, want the head %d it loaded", through, V)
		}
		if markdown := peerMarkdown(alice); !strings.Contains(markdown, obsoleteMark) {
			t.Fatalf("process A's browser reads %q, want the branch %q the replacements take out", markdown, obsoleteMark)
		}
		return pair, alice, first, V
	}

	// regrow appends one row per markdown onto the stored history as the other process does
	// (taskB.persistence), each update carrying the stored document to that whole markdown.
	regrow := func(t *testing.T, pair processPair, client crdt.ClientID, markdowns ...string) {
		t.Helper()
		writer := newProofHistory(t, client, storedUpdatesInOrder(t, pair.database, pair.artifactID)...)
		for _, markdown := range markdowns {
			if _, err := pair.taskB.persistence.AppendUpdate(ctx, pair.artifactID, writer.write(markdown)); err != nil {
				t.Fatalf("append %q onto the stored history: %v", markdown, err)
			}
		}
	}

	// requireRoomReloaded starts A's room sync, whose first sweep makes the follower's decision,
	// and asserts the replaced room's outcome. It reads the reloaded text before it reports a room left standing:
	// a room the decision wrongly left open answers the next browser itself, with the branch it
	// still holds, so that text is what names the defect.
	requireRoomReloaded := func(t *testing.T, pair processPair, alice *docstest.Peer, first *crdt.Doc, what string) {
		t.Helper()
		runCatchUps(t, pair.taskA)
		awaitCatchUpLane(t, pair.taskA)
		ended := false
		if pair.taskA.srv.GetDoc(pair.artifactID) != first {
			requireEnds(t, alice, what)
			ended = true
		}
		stored := storedMarkdown(t, pair.database, pair.artifactID)
		reloaded := connectPeer(t, pair.serverA.URL, pair.artifactID, "alice")
		if ended {
			_ = reloaded.WaitForText(peerMarkdown, stored, roomWait(t))
		} else {
			// The decision left A's first instance standing, so this browser reads that room
			// rather than the stored history and will never reach the stored text: wait for the
			// copy it does get, which is what names the defect below.
			testwait.Until(t, "the browser connecting to process A to receive a document", func() (string, bool) {
				markdown := peerMarkdown(reloaded)
				return markdown, markdown != ""
			})
		}
		switch markdown := peerMarkdown(reloaded); {
		case markdown != stored:
			t.Fatalf("%s: a browser connecting to process A reads %q, want the stored text %q", what, markdown, stored)
		case strings.Contains(markdown, obsoleteMark):
			t.Fatalf("%s: a browser connecting to process A still reads the obsolete branch %q in %q", what, obsoleteMark, markdown)
		}
		if !ended {
			t.Fatalf("%s: process A's first room instance stayed resident, so its browser's socket never ended", what)
		}
	}

	t.Run("prune and regrow past V", func(t *testing.T) {
		pair, alice, first, V := setupBehind(t)
		// The prune takes the branch out below the room's cursor, and the appends after it carry
		// the head past that cursor again: every version the room stands on is stored, the lowest
		// stored version is below it and the head is above it, so the bounds are those of a
		// history the room could be caught up from. Only the generation the prune raised says
		// that the rows at and below the cursor are no longer the ones the room holds.
		if err := NewPgVersioned(pair.database).PruneAfter(ctx, pair.artifactID, persistence.Version(V-1), nil); err != nil {
			t.Fatalf("prune below the room's cursor: %v", err)
		}
		regrow(t, pair, 981, "Base line.\n\nRegrown one.\n", "Base line.\n\nRegrown one.\n\nRegrown two.\n")

		generation, head := docRoomStateRow(t, pair.database, pair.artifactID)
		if generation != 1 || head <= V {
			t.Fatalf("the prune and its regrowth left the row (%d, %d), want generation 1 at a head past %d", generation, head, V)
		}
		if low := lowestStoredVersion(t, pair.database, pair.artifactID); low == 0 || low > V {
			t.Fatalf("the regrown history's lowest stored version is %d, want one at or below the room's cursor %d: nothing here is tested unless the bounds read as intact", low, V)
		}
		requireRoomReloaded(t, pair, alice, first, "prune and regrow past V")
	})

	t.Run("prune and regrow to V", func(t *testing.T) {
		pair, alice, first, V := setupBehind(t)
		if err := NewPgVersioned(pair.database).PruneAfter(ctx, pair.artifactID, persistence.Version(V-1), nil); err != nil {
			t.Fatalf("prune below the room's cursor: %v", err)
		}
		regrow(t, pair, 982, "Base line.\n\nRegrown to the same head.\n")

		generation, head := docRoomStateRow(t, pair.database, pair.artifactID)
		if generation != 1 || head != V {
			t.Fatalf("the prune and its regrowth left the row (%d, %d), want generation 1 at the room's own head %d", generation, head, V)
		}
		requireRoomReloaded(t, pair, alice, first, "prune and regrow to V")
	})

	t.Run("rebuild", func(t *testing.T) {
		pair, alice, first, V := setupBehind(t)
		// A rebuild seeds head+1. The build before's prune, which writes no row and raises no
		// generation, first lowers the head to V-1, so the rebuild's seed stands at the room's own
		// version V: the lowest stored version and the head are both V, the bounds of a history
		// the room already holds all of. Only the generation the rebuild raised says that row V is
		// no longer the one the room holds.
		pruneAsTheBuildBefore(t, pair.database, pair.artifactID, V-1)
		replaceStoredHistory(t, pair.database, pair.artifactID, "Rebuilt on the other process.\n")

		generation, head := docRoomStateRow(t, pair.database, pair.artifactID)
		if generation != 1 || head != V {
			t.Fatalf("the rebuild left the row (%d, %d), want generation 1 at the room's own head %d", generation, head, V)
		}
		if low := lowestStoredVersion(t, pair.database, pair.artifactID); low != V {
			t.Fatalf("the rebuilt history's lowest stored version is %d, want the room's cursor %d: nothing here is tested unless the bounds read as intact", low, V)
		}
		requireRoomReloaded(t, pair, alice, first, "rebuild")
	})

	t.Run("delete then appends", func(t *testing.T) {
		pair, alice, first, V := setupBehind(t)
		if err := NewPgVersioned(pair.database).Delete(ctx, pair.artifactID); err != nil {
			t.Fatalf("delete the document's stored history: %v", err)
		}
		// The emptied history numbers from 1 again, so the appends reuse the versions the room
		// stands on and carry the head past its cursor: the bounds read as intact here too.
		regrow(t, pair, 983,
			"Written after the delete.\n",
			"Written after the delete.\n\nAnd again.\n",
			"Written after the delete.\n\nAnd again.\n\nAnd once more.\n")

		generation, head := docRoomStateRow(t, pair.database, pair.artifactID)
		if generation != 1 || head <= V {
			t.Fatalf("the delete and its appends left the row (%d, %d), want generation 1 at a head past %d", generation, head, V)
		}
		if low := lowestStoredVersion(t, pair.database, pair.artifactID); low == 0 || low > V {
			t.Fatalf("the history written after the delete starts at version %d, want one at or below the room's cursor %d", low, V)
		}
		requireRoomReloaded(t, pair, alice, first, "delete then appends")
	})

	t.Run("same generation, higher head", func(t *testing.T) {
		pair, alice, first, V := setupBehind(t)
		const appended = "Base line.\n\nObsolete branch.\n\nBob's paragraph.\n"
		regrow(t, pair, 984, appended)

		generation, head := docRoomStateRow(t, pair.database, pair.artifactID)
		if generation != 0 || head != V+1 {
			t.Fatalf("the append left the row (%d, %d), want generation 0 at %d", generation, head, V+1)
		}

		runCatchUps(t, pair.taskA)
		awaitCatchUpLane(t, pair.taskA)
		if pair.taskA.srv.GetDoc(pair.artifactID) != first {
			t.Fatal("same generation, higher head: process A's room was closed, want it caught up from the stored rows")
		}
		select {
		case <-alice.Ended:
			t.Fatal("same generation, higher head: the browser's socket on process A ended, want it left open")
		default:
		}
		stored := storedMarkdown(t, pair.database, pair.artifactID)
		if err := alice.WaitForText(peerMarkdown, stored, roomWait(t)); err != nil {
			t.Fatalf("same generation, higher head: the browser on process A never read the appended row (%q, want %q): %v",
				peerMarkdown(alice), stored, err)
		}
		if roomBehind(t, pair.taskA, pair.artifactID) {
			t.Fatal("same generation, higher head: process A's room stands behind the head after its catch-up")
		}
	})

	t.Run("the build before's prune", func(t *testing.T) {
		pair, alice, first, V := setupBehind(t)
		// The build before replaces a history and writes no row, so the generation stays where
		// the room read it and the bounds rule beside it is what closes the room: the head this
		// prune leaves is below the room's cursor.
		pruneAsTheBuildBefore(t, pair.database, pair.artifactID, V-1)

		generation, head := docRoomStateRow(t, pair.database, pair.artifactID)
		if generation != 0 || head != V {
			t.Fatalf("the build before's prune left the row (%d, %d), want the (0, %d) it found: that build writes no row", generation, head, V)
		}
		if stored := storedHead(t, pair.database, pair.artifactID); stored != V-1 {
			t.Fatalf("the build before's prune left the stored head at %d, want %d", stored, V-1)
		}
		requireRoomReloaded(t, pair, alice, first, "the build before's prune")
	})
}

// lowestStoredVersion is the lowest version the document's stored history holds, 0 for an empty
// history: the bound a catch-up reads beside the head to tell a room standing behind an intact
// history from one whose history was replaced under it.
func lowestStoredVersion(t *testing.T, database *store.Store, artifactID string) int64 {
	t.Helper()
	var low int64
	if err := database.Pool.QueryRow(testwait.Context(t), `
		select coalesce(min(version), 0) from doc_updates where artifact_id = $1
	`, artifactID).Scan(&low); err != nil {
		t.Fatalf("read the document's lowest stored version: %v", err)
	}
	return low
}
