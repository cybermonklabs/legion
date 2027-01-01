package docs

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var legacyRoomChannels = []string{
	"dispatch_doc_head",
	"dispatch_doc_changed",
	"dispatch_doc_removed",
	"dispatch_doc_query",
	"dispatch_doc_answer",
	"dispatch_issue_open_changed",
}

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

func openRelayReaders(t *testing.T, pair processPair) (onA, onB *docstest.Peer) {
	t.Helper()
	onA = pair.openReader(t, pair.serverA, "alice")
	takeQueryOwner(t, pair.taskA, pair.artifactID)
	onB = pair.openReader(t, pair.serverB, "bob")
	awaitRelayRoom(t, pair.taskB, pair.artifactID)
	return onA, onB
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
	awaitRoomKeeper(t, service.roomReread.keeper)
}

func awaitRoomKeeper(t *testing.T, keeper *roomKeeper) {
	t.Helper()
	testwait.Eventually(t, "the room keeper to take the loaded rooms up", func() bool {
		keeper.mu.Lock()
		defer keeper.mu.Unlock()
		return len(keeper.arriving) == 0 && !keeper.full
	})
	keeper.signal()
	testwait.Eventually(t, "the room keeper to finish the loaded rooms' claims", func() bool { return len(keeper.wake) == 0 })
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
