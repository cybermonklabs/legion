package docs

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func tapRelays(t *testing.T, pair processPair) <-chan envoybus.RoomMessage {
	t.Helper()
	subject, err := envoybus.RoomSubject(pair.artifactID, string(roombus.KindRelay))
	if err != nil {
		t.Fatalf("name the document's relay subject: %v", err)
	}
	heard := make(chan envoybus.RoomMessage, 64)
	tap, err := pair.roomsB.Subscribe(subject, envoybus.QueueBound{Messages: 64, Bytes: 16 << 20}, func(message envoybus.RoomMessage) {
		var relay roombus.Relay
		if err := json.Unmarshal(message.Data, &relay); err != nil {
			t.Errorf("decode the tapped relay: %v", err)
		} else {
			var head uint64
			ctx, cancel := context.WithTimeout(context.Background(), roomWait(t))
			err := pair.database.Pool.QueryRow(ctx, `select coalesce(max(version), 0) from doc_updates where artifact_id = $1`, pair.artifactID).Scan(&head)
			cancel()
			if err != nil || head < relay.Head {
				t.Errorf("the tap heard head %d before it was committed: the store has head %d, error %v", relay.Head, head, err)
			}
		}
		message.Data = bytes.Clone(message.Data)
		select {
		case heard <- message:
		default:
			t.Errorf("the test read no relay on %s", message.Subject)
		}
	}, func(message envoybus.RoomMessage) {
		t.Errorf("the tap dropped a relay on %s", message.Subject)
	})
	if err != nil {
		t.Fatalf("tap the document's relays: %v", err)
	}
	testcleanup.Add(t, func() {
		if err := tap.Close(); err != nil {
			t.Errorf("close the relay tap: %v", err)
		}
	})
	awaitTap(t, pair)
	return heard
}

func awaitTap(t *testing.T, pair processPair) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Eventually(t, "a round trip on process B's connection, which the bus answers only after it took the tap's subscription", func() bool {
		return pair.taskB.roomBus.Probe(ctx, pair.taskA.ProcessID()) == nil
	})
}

func decodeRelay(t *testing.T, message envoybus.RoomMessage) roombus.Relay {
	t.Helper()
	var relay roombus.Relay
	if err := json.Unmarshal(message.Data, &relay); err != nil {
		t.Fatalf("decode the relay on %s: %v", message.Subject, err)
	}
	return relay
}

func historyStatements(statements []string) []string {
	return slices.DeleteFunc(slices.Clone(statements), func(sql string) bool {
		return !slices.ContainsFunc([]string{
			"doc_updates", "doc_snapshots", "doc_checkpoints", "doc_guarded_ranges", "doc_room_state",
		}, func(table string) bool { return strings.Contains(sql, table) })
	})
}

func awaitStoredText(t *testing.T, pair processPair, browser *docstest.Peer, what string) {
	t.Helper()
	stored := storedMarkdown(t, pair.database, pair.artifactID)
	if err := browser.AwaitText(t, peerMarkdown, stored); err != nil {
		t.Fatalf("%s: the browser reads %q, want the stored text %q: %v", what, peerMarkdown(browser), stored, err)
	}
}

func awaitRelayRoom(t *testing.T, service *Service, room string) {
	t.Helper()
	testwait.Eventually(t, "the loaded room's catch-up reservation to finish", func() bool {
		service.catchUps.mu.Lock()
		defer service.catchUps.mu.Unlock()
		_, loading := service.catchUps.loading[room]
		_, pending := service.catchUps.pending[room]
		_, deferred := service.catchUps.deferred[room]
		return !loading && !pending && !deferred
	})
	awaitCatchUpLane(t, service)
}

func TestARelayedBatchOfTheSecondProcessReachesTheFirstRoomAfterItsCommit(t *testing.T) {
	t.Parallel()
	pair := newBusProcessPair(t)
	relayAlone(t, pair.taskA, roombus.FaultSettings{})
	relayAlone(t, pair.taskB, roombus.FaultSettings{})
	closeDocumentRoom(t, pair.taskA, pair.artifactID)
	if _, err := pair.database.Pool.Exec(testwait.Context(t), `
		update doc_room_state set generation = generation + 1 where artifact_id = $1
	`, pair.artifactID); err != nil {
		t.Fatalf("raise the stored generation before either room loads: %v", err)
	}
	base := storedHead(t, pair.database, pair.artifactID)
	if generation, head := docRoomStateRow(t, pair.database, pair.artifactID); generation != 1 || head != base {
		t.Fatalf("the document stands at generation %d and head %d before the rooms load, want 1 and %d", generation, head, base)
	}
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")
	awaitRelayRoom(t, pair.taskA, pair.artifactID)
	awaitRelayRoom(t, pair.taskB, pair.artifactID)
	room := pair.taskA.srv.GetDoc(pair.artifactID)
	cursor := pair.taskA.cursorOf(room)
	if stand, want := cursor.stand(), (roomStand{through: base, generation: 1}); stand != want {
		t.Fatalf("process A's room loaded at %+v, want %+v", stand, want)
	}
	relays := tapRelays(t, pair)
	before := storedRows(t, pair.database, pair.artifactID)
	drain(pair.catchUpsA.reads)
	drain(pair.catchUpsA.decided)

	commit := armCommitFailure(t, pair.database, pair.artifactID)
	editAsBrowser(t, pair.taskB, pair.artifactID, bob, "First.\n\nSecond.\n\nBob's line.\n")
	commit.awaitWaitingCommit(t)
	fence := uuid.NewString()
	pair.taskB.roomBus.PublishRelay(roombus.Relay{Room: fence, Head: 1})
	waitNote(t, pair.catchUpsA.decided, fence, "process A to take a relay that process B sent behind all its earlier ones")
	if text := docMarkdown(room); text != "First.\n\nSecond.\n" {
		t.Fatalf("process A's room reads %q while process B's append waits in its commit, want the text without it", text)
	}
	commit.freeLock(t)
	waitForLandedAppends(t, pair.taskB, pair.artifactID)

	first := testwait.Receive(t, "the relay of process B's committed append", relays)
	relay := decodeRelay(t, first)
	rows := storedRows(t, pair.database, pair.artifactID)
	if len(rows) != len(before)+1 {
		t.Fatalf("one append left versions %v, want one more than %v", rowVersions(rows), rowVersions(before))
	}
	if relay.Sender != pair.taskB.ProcessID() || relay.Generation != 1 || relay.First != uint64(base+1) || relay.Head != uint64(base+1) {
		t.Fatalf("the relay is from %q at generation %d, versions %d to %d; want process B's %q at generation 1, version %d alone",
			relay.Sender, relay.Generation, relay.First, relay.Head, pair.taskB.ProcessID(), base+1)
	}
	if len(relay.Updates) != 1 || !bytes.Equal(relay.Updates[0], rows[len(rows)-1].update) {
		t.Fatalf("the relay carries %d updates, want the stored row's bytes alone", len(relay.Updates))
	}
	waitNote(t, pair.catchUpsA.decided, pair.artifactID, "process A to take process B's relay")
	awaitStoredText(t, pair, alice, "after process B's relayed append")

	if err := pair.roomsB.Publish(first.Subject, first.Data); err != nil {
		t.Fatalf("send the same relay again: %v", err)
	}
	waitNote(t, pair.catchUpsA.decided, pair.artifactID, "process A to take the replayed relay")
	awaitCatchUpLane(t, pair.taskA)
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	requireRowsAsStored(t, pair.database, pair.artifactID, rows)
	if through, above := cursor.held(); through != base+1 || len(above) != 0 {
		t.Fatalf("process A's room holds the versions through %d and %v after the replay, want through %d alone", through, above, base+1)
	}
	for reader, text := range map[string]string{"room": docMarkdown(room), "browser": peerMarkdown(alice)} {
		if count := strings.Count(text, "Bob's line."); count != 1 {
			t.Fatalf("process A's %s reads Bob's line %d times in %q, want once", reader, count, text)
		}
	}
	if reads := countNotes(pair.catchUpsA.reads, pair.artifactID); reads != 0 {
		t.Fatalf("process A read the stored history %d times to take the relays in, want none", reads)
	}
	if pair.taskA.srv.GetDoc(pair.artifactID) != room {
		t.Fatal("process A's room was replaced, want the relay applied to the room it held")
	}
}

func afterRelaySends(t *testing.T, pair processPair) {
	t.Helper()
	subject, err := envoybus.RoomSubject(pair.artifactID, string(roombus.KindSignal))
	if err != nil {
		t.Fatalf("name the sending queue's marker subject: %v", err)
	}
	heard := make(chan struct{}, 1)
	tap, err := pair.roomsB.Subscribe(subject, envoybus.QueueBound{Messages: 16, Bytes: 1 << 20}, func(message envoybus.RoomMessage) {
		var signal roombus.Signal
		if err := json.Unmarshal(message.Data, &signal); err == nil && signal.Issue == "relay-send-marker" {
			select {
			case heard <- struct{}{}:
			default:
			}
		}
	}, nil)
	if err != nil {
		t.Fatalf("tap the sending queue's marker: %v", err)
	}
	defer func() {
		if err := tap.Close(); err != nil {
			t.Errorf("close the sending queue's marker tap: %v", err)
		}
	}()
	awaitTap(t, pair)
	pair.taskA.roomBus.PublishSignal(roombus.Signal{
		Room: pair.artifactID, Change: roombus.ChangeHead, Issue: "relay-send-marker",
	})
	testwait.Receive(t, "the sending queue to finish the relays before its marker", heard)
}

func TestADroppedRelayOfADocumentWithNoRoomHereQueuesNothing(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	lane := newRoomSyncLane(roomSyncHandler{})
	service.catchUps.attach(lane)
	service.RelayDropped(artifactID)
	if lane.pop() != nil {
		t.Fatal("a dropped relay queued a catch-up of a document that has no room here")
	}
}

func TestARelayOfADocumentWithNoRoomHereLoadsNothing(t *testing.T) {
	t.Parallel()
	pair := newBusProcessPair(t)
	relayAlone(t, pair.taskA, roombus.FaultSettings{})
	relayAlone(t, pair.taskB, roombus.FaultSettings{})
	relays := tapRelays(t, pair)
	alice := pair.openReader(t, pair.serverA, "alice")
	awaitCatchUpLane(t, pair.taskB)
	before := storedRows(t, pair.database, pair.artifactID)
	head := before[len(before)-1].version
	read := len(pair.traceB.Statements())
	drain(pair.catchUpsB.decided)

	editAsBrowser(t, pair.taskA, pair.artifactID, alice, "First.\n\nSecond.\n\nAlice's line.\n")
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	relay := decodeRelay(t, testwait.Receive(t, "the committed append's relay", relays))
	if relay.Sender != pair.taskA.ProcessID() || relay.First != uint64(head+1) || len(relay.Updates) != 1 {
		t.Fatalf("the relay is from %q at version %d with %d updates, want process A's %q at %d with one",
			relay.Sender, relay.First, len(relay.Updates), pair.taskA.ProcessID(), head+1)
	}
	waitNote(t, pair.catchUpsB.decided, pair.artifactID, "process B to finish with the relay of a document it has no room of")
	awaitRelayRoom(t, pair.taskB, pair.artifactID)
	if pair.taskB.roomHeld(pair.artifactID) || pair.taskB.currentLoad(pair.artifactID) != nil {
		t.Fatal("the relay loaded its document into process B, which had no room of it")
	}
	if made := historyStatements(pair.traceB.Statements()[read:]); len(made) != 0 {
		t.Fatalf("process B ran %d statements on the history of a document it has no room of, want none: %q", len(made), made)
	}
	if queueHolds(pair.taskB, pair.artifactID) {
		t.Fatal("the relay queued a compaction of the document's history in process B, which does not own the document")
	}
	if got := storedRows(t, pair.database, pair.artifactID); len(got) != len(before)+1 {
		t.Fatalf("one append left versions %v, want one more than %v", rowVersions(got), rowVersions(before))
	}

	pair.openReader(t, pair.serverB, "bob")
	if made := historyStatements(pair.traceB.Statements()[read:]); len(made) == 0 {
		t.Fatal("process B's recorded statements hold no history read once its room loaded, so their absence above shows nothing")
	}
}
