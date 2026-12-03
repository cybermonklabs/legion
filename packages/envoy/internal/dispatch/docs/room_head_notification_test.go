package docs

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// announceAsTheBuildBefore is the select list a build before this one announces a stored change
// with: announceDocumentHead as it stood at 8539e44, whose head notification carries {r, v, p}
// and no generation, followed by the bare twin. It is that build's fixture, so a payload this
// test reads without a g is one a real Postgres built from that build's own statement rather than
// JSON written in Go.
const announceAsTheBuildBefore = `select ` +
	`pg_notify('` + documentHeadChannel + `', json_build_object('r', $1::text, 'v', $2::bigint, 'p', $3::text)::text), ` +
	`pg_notify('` + documentChangedChannel + `', $1::text)`

// nextHeadPayload waits for the next documentHeadChannel payload naming artifactID and answers
// it, passing over the bare twins and any other document's.
func nextHeadPayload(t *testing.T, heard <-chan documentHeadNotification, artifactID, what string) string {
	t.Helper()
	deadline := time.After(roomWait(t))
	for {
		select {
		case got := <-heard:
			if got.channel != documentHeadChannel {
				continue
			}
			var announced documentHead
			if err := json.Unmarshal([]byte(got.payload), &announced); err != nil {
				t.Fatalf("%s: decode the head announcement %q: %v", what, got.payload, err)
			}
			if announced.R == artifactID {
				return got.payload
			}
		case <-deadline:
			t.Fatalf("%s: no head announcement for %s within %v", what, artifactID, roomWait(t))
		}
	}
}

// replayHeadPayload sends payload, one a real Postgres built for this document before, on
// documentHeadChannel: a notification delivered late, after the history it names has been
// replaced.
func replayHeadPayload(t *testing.T, database *store.Store, payload string) {
	t.Helper()
	if _, err := database.Pool.Exec(testwait.Context(t),
		`select pg_notify('`+documentHeadChannel+`', $1::text)`, payload); err != nil {
		t.Fatalf("replay the head announcement %q: %v", payload, err)
	}
}

// TestTheHeadNotificationCarriesTheGeneration is TD11 (dispatch://INFRA-7423, D3 and D8): the
// payload of a stored change carries the room generation that change left, and what this
// process's room sync does with one. Every payload here is one a real Postgres sent while the
// test listened - this build's from its own writes, the build before's from that build's select
// list (announceAsTheBuildBefore) - and the late one is a payload of this document replayed, not
// one written in Go.
func TestTheHeadNotificationCarriesTheGeneration(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)

	t.Run("a payload of this build carries the generation, one of the build before none", func(t *testing.T) {
		database := storetest.Open(t)
		artifactID := createDocument(t, database, "# Head notification")
		service, _ := newTestServiceInstance(t, database)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "Base line.\n")
		waitForLandedAppends(t, service, artifactID)

		heard := listenForDocumentChanges(t, database)
		writer := newProofHistory(t, 970, storedUpdatesInOrder(t, database, artifactID)...)
		if _, err := service.persistence.AppendUpdate(ctx, artifactID, writer.write("Base line.\n\nAnnounced.\n")); err != nil {
			t.Fatalf("append the change this build announces: %v", err)
		}
		generation, head := docRoomStateRow(t, database, artifactID)

		var announced documentHead
		payload := nextHeadPayload(t, heard, artifactID, "this build's announcement")
		if err := json.Unmarshal([]byte(payload), &announced); err != nil {
			t.Fatalf("decode this build's announcement %q: %v", payload, err)
		}
		if announced.G == nil {
			t.Fatalf("this build's announcement %q carries no generation", payload)
		}
		if announced.R != artifactID || announced.V != head || announced.P != service.processID || *announced.G != generation {
			t.Fatalf("this build's announcement reads {r:%s, v:%d, p:%s, g:%d}, want {r:%s, v:%d, p:%s, g:%d}",
				announced.R, announced.V, announced.P, *announced.G, artifactID, head, service.processID, generation)
		}

		if _, err := database.Pool.Exec(ctx, announceAsTheBuildBefore, artifactID, head, "the-build-before"); err != nil {
			t.Fatalf("announce as the build before: %v", err)
		}
		var before documentHead
		payload = nextHeadPayload(t, heard, artifactID, "the build before's announcement")
		if err := json.Unmarshal([]byte(payload), &before); err != nil {
			t.Fatalf("decode the build before's announcement %q: %v", payload, err)
		}
		if before.G != nil {
			t.Fatalf("the build before's announcement %q carries the generation %d, want none", payload, *before.G)
		}
		if before.R != artifactID || before.V != head || before.P != "the-build-before" {
			t.Fatalf("the build before's announcement reads {r:%s, v:%d, p:%s}, want {r:%s, v:%d, p:the-build-before}",
				before.R, before.V, before.P, artifactID, head)
		}
	})

	t.Run("this process's own payload raises the kept head and not the cursor", func(t *testing.T) {
		database := storetest.Open(t)
		artifactID := createDocument(t, database, "# Own payload")
		service, _ := newTestServiceInstance(t, database)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "Base line.\n")
		if err := service.warmLiveDocument(ctx, artifactID); err != nil {
			t.Fatalf("load the document's room: %v", err)
		}
		waitForLandedAppends(t, service, artifactID)
		notes := runCatchUps(t, service)
		awaitCatchUpLane(t, service)
		drain(notes.reads)
		drain(notes.decided)

		live := service.srv.GetDoc(artifactID)
		if live == nil {
			t.Fatal("the service holds no room of the document")
		}
		cursor := service.cursorOf(live)
		if cursor == nil {
			t.Fatal("the room lists no cursor")
		}
		through := cursor.heldThrough()

		// This process's own append, outside the room: its payload names this process, so room
		// sync drops it with its bare twin and asks for no catch-up, and nothing of it reaches
		// the room's cursor. The kept head takes it all the same.
		writer := newProofHistory(t, 971, storedUpdatesInOrder(t, database, artifactID)...)
		if _, err := service.persistence.AppendUpdate(ctx, artifactID, writer.write("Base line.\n\nThis process wrote.\n")); err != nil {
			t.Fatalf("append as this process: %v", err)
		}
		generation, head := docRoomStateRow(t, database, artifactID)
		if head <= through {
			t.Fatalf("this process's append left the row at (%d, %d), want a head past the room's cursor %d", generation, head, through)
		}
		waitNote(t, notes.decided, artifactID, "this process's own head notification to be decided")
		awaitCatchUpLane(t, service)

		requireKeptRoomHead(t, service, artifactID, generation, head, "after this process's own payload")
		if now := cursor.heldThrough(); now != through {
			t.Fatalf("this process's own payload moved the room's cursor from %d to %d", through, now)
		}
		if reads := countNotes(notes.reads, artifactID); reads != 0 {
			t.Fatalf("this process's own payload asked for %d catch-ups, want none", reads)
		}
	})

	t.Run("a late payload of an older generation changes nothing", func(t *testing.T) {
		database := storetest.Open(t)
		artifactID := createDocument(t, database, "# Late payload")
		service, _ := newTestServiceInstance(t, database)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "Base line.\n")
		waitForLandedAppends(t, service, artifactID)

		// The payload of a change made before the history was replaced: a real announcement of
		// this document at the generation the row then held.
		heard := listenForDocumentChanges(t, database)
		persist := NewPgVersioned(database)
		writer := newProofHistory(t, 972, storedUpdatesInOrder(t, database, artifactID)...)
		if _, err := persist.AppendUpdate(ctx, artifactID, writer.write("Base line.\n\nBefore the prune.\n")); err != nil {
			t.Fatalf("append the change the late payload announces: %v", err)
		}
		late := nextHeadPayload(t, heard, artifactID, "the payload that arrives late")
		head := storedHead(t, database, artifactID)

		// The prune replaces the history at a higher generation, and the room loads on it.
		if err := persist.PruneAfter(ctx, artifactID, persistence.Version(head-1), nil); err != nil {
			t.Fatalf("prune the document's history: %v", err)
		}
		generation, prunedHead := docRoomStateRow(t, database, artifactID)
		if generation == 0 || prunedHead >= head {
			t.Fatalf("the prune left the row at (%d, %d), want a raised generation at a head below %d", generation, prunedHead, head)
		}
		if err := service.warmLiveDocument(ctx, artifactID); err != nil {
			t.Fatalf("load the document's room on the pruned history: %v", err)
		}
		notes := runCatchUps(t, service)
		awaitCatchUpLane(t, service)
		drain(notes.reads)
		drain(notes.decided)
		live := service.srv.GetDoc(artifactID)
		if live == nil {
			t.Fatal("the service holds no room of the pruned document")
		}
		cursor := service.cursorOf(live)
		if cursor == nil {
			t.Fatal("the room lists no cursor")
		}
		through := cursor.heldThrough()

		// The late payload names a head past the room's cursor at a generation below the room's,
		// which is a history this room no longer stands on: it is dropped, and nothing reads the
		// store for it.
		replayHeadPayload(t, database, late)
		waitNote(t, notes.decided, artifactID, "the late payload to be decided")
		awaitCatchUpLane(t, service)

		if reads := countNotes(notes.reads, artifactID); reads != 0 {
			t.Fatalf("the late payload asked for %d catch-ups, want none", reads)
		}
		if service.srv.GetDoc(artifactID) != live {
			t.Fatal("the late payload closed the room")
		}
		if now := cursor.heldThrough(); now != through {
			t.Fatalf("the late payload moved the room's cursor from %d to %d", through, now)
		}
		requireKeptRoomHead(t, service, artifactID, generation, prunedHead, "after the late payload")
	})

	t.Run("a transaction that rolls back announces nothing", func(t *testing.T) {
		database := storetest.Open(t)
		artifactID := createDocument(t, database, "# Rolled back")
		service, _ := newTestServiceInstance(t, database)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "Base line.\n")
		waitForLandedAppends(t, service, artifactID)
		before := roomHeadThrough(t, ctx, database.Pool, artifactID, "before the rolled back transaction")

		heard := listenForDocumentChanges(t, database)
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the transaction that rolls back: %v", err)
		}
		defer tx.Rollback(ctx)
		writer := newProofHistory(t, 973, storedUpdatesInOrder(t, database, artifactID)...)
		if _, err := NewPgVersioned(database).AppendUpdateTx(ctx, tx, artifactID, writer.write("Base line.\n\nRolled back.\n"), true); err != nil {
			t.Fatalf("append inside the transaction that rolls back: %v", err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatalf("roll the transaction back: %v", err)
		}

		requireNoAnnouncement(t, heard, "a transaction that rolled back")
		requireRoomHead(t, roomHeadThrough(t, ctx, database.Pool, artifactID, "after the rollback"),
			before, "after the rollback")
	})
}
