package docs

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const headPayloadOfTheBuildBefore = `json_build_object('r', $1::text, 'v', $2::bigint, 'p', $3::text)::text`

const announceAsTheBuildBefore = `select ` +
	`pg_notify('` + documentHeadChannel + `', ` + headPayloadOfTheBuildBefore + `), ` +
	`pg_notify('` + documentChangedChannel + `', $1::text)`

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

func replayHeadPayload(t *testing.T, database *store.Store, payload string) {
	t.Helper()
	if _, err := database.Pool.Exec(testwait.Context(t),
		`select pg_notify('`+documentHeadChannel+`', $1::text)`, payload); err != nil {
		t.Fatalf("replay the head announcement %q: %v", payload, err)
	}
}

// TestTheHeadNotificationCarriesTheGeneration: the
// payload of a stored change carries the room generation that change left, and what this
// process's room sync does with one. Every payload here is one a real Postgres built: this
// build's from its own writes, the build before's from that build's expression
// (headPayloadOfTheBuildBefore), heard by the test or sent to this process on the head channel,
// and the late one is a payload of this document replayed, not one written in Go.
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
		setRoomFaults(t, service, roombus.FaultSettings{RereadOff: true})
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

		writer := newProofHistory(t, 971, storedUpdatesInOrder(t, database, artifactID)...)
		if _, err := service.persistence.AppendUpdate(ctx, artifactID, writer.write("Base line.\n\nThis process wrote.\n")); err != nil {
			t.Fatalf("append as this process: %v", err)
		}
		generation, head := docRoomStateRow(t, database, artifactID)
		if head <= through {
			t.Fatalf("this process's append left the row at (%d, %d), want a head past the room's cursor %d", generation, head, through)
		}
		waitNote(t, notes.decided, artifactID, "this process's own head notification to be decided")
		waitNote(t, notes.decided, artifactID, "the bare twin of this process's own head notification to be decided")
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

		heard := listenForDocumentChanges(t, database)
		persist := NewPgVersioned(database)
		writer := newProofHistory(t, 972, storedUpdatesInOrder(t, database, artifactID)...)
		appendUpdates(t, persist, artifactID, writer.write("Base line.\n\nBefore the prune.\n"))
		late := nextHeadPayload(t, heard, artifactID, "the payload that arrives late")
		head := storedHead(t, database, artifactID)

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
		setRoomFaults(t, service, roombus.FaultSettings{RereadOff: true})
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

	t.Run("a payload of the build before raises nothing and its head decides", func(t *testing.T) {
		database := storetest.Open(t)
		artifactID := createDocument(t, database, "# The build before's payload")
		service, _ := newTestServiceInstance(t, database)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "Base line.\n")
		waitForLandedAppends(t, service, artifactID)

		persist := NewPgVersioned(database)
		writer := newProofHistory(t, 973, storedUpdatesInOrder(t, database, artifactID)...)
		appendUpdates(t, persist, artifactID, writer.write("Base line.\n\nBefore the prune.\n"))
		head := storedHead(t, database, artifactID)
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
		decisions := watchDecisions(t, service)
		setRoomFaults(t, service, roombus.FaultSettings{RereadOff: true})
		runRoomSync(t, newRoomSync(service))
		awaitCatchUpLane(t, service)
		live := service.srv.GetDoc(artifactID)
		if live == nil {
			t.Fatal("the service holds no room of the pruned document")
		}
		cursor := service.cursorOf(live)
		if cursor == nil {
			t.Fatal("the room lists no cursor")
		}
		if through := cursor.heldThrough(); through != prunedHead {
			t.Fatalf("the room loaded through %d, want the pruned head %d", through, prunedHead)
		}
		requireKeptRoomHead(t, service, artifactID, generation, prunedHead, "after the load")

		version := appendAsTheBuildBefore(t, database, artifactID)
		reached, resume := decisions.hold(t, artifactID)
		if _, err := database.Pool.Exec(ctx, `select pg_notify('`+documentHeadChannel+`', `+headPayloadOfTheBuildBefore+`)`,
			artifactID, version, "the-build-before"); err != nil {
			t.Fatalf("send the build before's head notification: %v", err)
		}
		testwait.Receive(t, "the build before's head notification to be decided", reached)
		requireKeptRoomHead(t, service, artifactID, generation, prunedHead, "once the build before's payload was decided")
		if now := cursor.heldThrough(); now != prunedHead {
			t.Fatalf("the room's cursor stood at %d once the build before's payload was decided, want %d until a catch-up runs", now, prunedHead)
		}
		resume()
		waitNote(t, decisions.decided, artifactID, "the build before's head notification to go on once let go")
		awaitCatchUpLane(t, service)

		if service.srv.GetDoc(artifactID) != live {
			t.Fatal("the build before's payload closed the room")
		}
		if now := cursor.heldThrough(); now != version {
			t.Fatalf("the build before's payload for version %d, past the room's cursor %d, left the cursor at %d: want the catch-up it asks for to bring the room to %d",
				version, prunedHead, now, version)
		}
		requireKeptRoomHead(t, service, artifactID, generation, version, "after the catch-up the build before's payload asked for")
	})
}
