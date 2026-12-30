//go:build testhooks

package docs

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func relayAlone(t *testing.T, service *Service, faults roombus.FaultSettings) {
	t.Helper()
	faults.DropLegacy, faults.RereadOff = legacyRoomChannels, true
	faults.DropReceived = append(faults.DropReceived, roombus.KindSignal)
	if err := service.roomFaults.Set(faults); err != nil {
		t.Fatalf("leave the relay as the only path between the rooms: %v", err)
	}
}

func TestARelayedBatchReachesTheOtherRoomOnce(t *testing.T) {
	t.Parallel()
	pair := newBusProcessPair(t, func(pair processPair) {
		relayAlone(t, pair.taskA, roombus.FaultSettings{})
		relayAlone(t, pair.taskB, roombus.FaultSettings{})
	})
	relays := tapRelays(t, pair)
	pattern, err := envoybus.RoomPattern("*", string(roombus.KindSignal))
	if err != nil {
		t.Fatalf("name the room signals: %v", err)
	}
	signals := docstest.NewSignalRecorder()
	signalTap, err := pair.roomsB.Subscribe(pattern, envoybus.QueueBound{Messages: 64, Bytes: 1 << 20}, func(message envoybus.RoomMessage) {
		if err := signals.Publish(message.Subject, message.Data); err != nil {
			t.Error(err)
		}
	}, nil)
	if err != nil {
		t.Fatalf("tap the room signals: %v", err)
	}
	testcleanup.Add(t, func() {
		if err := signalTap.Close(); err != nil {
			t.Errorf("close the room signal tap: %v", err)
		}
	})
	awaitTap(t, pair)
	publishedSignals := func() []roombus.Signal {
		fence := roombus.Signal{Room: uuid.NewString(), Change: roombus.ChangeHead}
		pair.taskA.roomBus.PublishSignal(fence)
		return slices.DeleteFunc(signals.TakeBefore(t, fence), func(signal roombus.Signal) bool {
			return signal.Room != pair.artifactID || signal.Sender != pair.taskA.ProcessID()
		})
	}
	requireHeadSignal := func(head uint64) {
		t.Helper()
		want := roombus.Signal{
			Room: pair.artifactID, Sender: pair.taskA.ProcessID(), Change: roombus.ChangeHead,
			Generation: 0, Head: head,
		}
		if got := publishedSignals(); !slices.Equal(got, []roombus.Signal{want}) {
			t.Fatalf("the append published signals %+v, want its committed head once: %+v", got, want)
		}
	}
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")
	awaitRelayRoom(t, pair.taskB, pair.artifactID)
	room := pair.taskB.srv.GetDoc(pair.artifactID)
	before := storedRows(t, pair.database, pair.artifactID)
	head := before[len(before)-1].version
	read := len(pair.traceB.Statements())
	drain(pair.catchUpsB.decided)
	publishedSignals()
	drain(pair.appendReleasesA)

	editAsBrowser(t, pair.taskA, pair.artifactID, alice, "First.\n\nSecond.\n\nAlice's first line.\n")
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	waitNote(t, pair.appendReleasesA, pair.artifactID, "the appender to queue its relay and head signal")
	first := testwait.Receive(t, "the relay of the committed append", relays)
	relay := decodeRelay(t, first)
	rows := storedRows(t, pair.database, pair.artifactID)
	if len(rows) != len(before)+1 {
		t.Fatalf("one append left versions %v, want one more than %v", rowVersions(rows), rowVersions(before))
	}
	if relay.Sender != pair.taskA.ProcessID() || relay.Generation != 0 || relay.First != uint64(head+1) || relay.Head != uint64(head+1) {
		t.Fatalf("the relay is from %q at generation %d, versions %d to %d; want process A's %q at generation 0, version %d alone",
			relay.Sender, relay.Generation, relay.First, relay.Head, pair.taskA.ProcessID(), head+1)
	}
	if len(relay.Updates) != 1 || !bytes.Equal(relay.Updates[0], rows[len(rows)-1].update) {
		t.Fatalf("the relay carries %d updates, want the stored row's bytes alone", len(relay.Updates))
	}
	requireHeadSignal(relay.Head)
	awaitStoredText(t, pair, bob, "after the relayed append")
	waitNote(t, pair.catchUpsB.decided, pair.artifactID, "the first relay to be consumed")

	if err := pair.roomsA.Publish(first.Subject, first.Data); err != nil {
		t.Fatalf("send the same relay again: %v", err)
	}
	if again := testwait.Receive(t, "the relay that was sent again", relays); !bytes.Equal(again.Data, first.Data) {
		t.Fatal("the tap heard another relay in place of the one that was sent again")
	}
	waitNote(t, pair.catchUpsB.decided, pair.artifactID, "the replayed relay to be consumed")
	awaitCatchUpLane(t, pair.taskB)
	if got := publishedSignals(); len(got) != 0 {
		t.Fatalf("replaying the relay published signals %+v, want none", got)
	}
	drain(pair.appendReleasesA)
	editAsBrowser(t, pair.taskA, pair.artifactID, alice, "First.\n\nSecond.\n\nAlice's first line.\n\nAlice's second line.\n")
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	waitNote(t, pair.appendReleasesA, pair.artifactID, "the next appender to queue its relay and head signal")
	next := decodeRelay(t, testwait.Receive(t, "the next committed append's relay", relays))
	if next.First != relay.Head+1 || next.Head != relay.Head+1 || len(next.Updates) != 1 {
		t.Fatalf("the next append relayed %+v, want one update directly after head %d", next, relay.Head)
	}
	requireHeadSignal(next.Head)
	awaitStoredText(t, pair, bob, "after the replay and the next append")

	if made := historyStatements(pair.traceB.Statements()[read:]); len(made) != 0 {
		t.Fatalf("process B ran %d statements on the document's history to take the relays in, want none: %q", len(made), made)
	}
	if got := storedRows(t, pair.database, pair.artifactID); len(got) != len(before)+2 {
		t.Fatalf("two appends and a replay left versions %v, want two more than %v", rowVersions(got), rowVersions(before))
	}
	text := peerMarkdown(bob)
	for _, line := range []string{"Alice's first line.", "Alice's second line."} {
		if count := strings.Count(text, line); count != 1 {
			t.Fatalf("process B's browser reads %q %d times in %q, want once", line, count, text)
		}
	}
	if pair.taskB.srv.GetDoc(pair.artifactID) != room {
		t.Fatal("process B's room was replaced, want the relays applied to the room it held")
	}
}

func TestADroppedRelayedBatchIsRepairedByTheNextEdit(t *testing.T) {
	t.Parallel()
	pair := newBusProcessPair(t, func(pair processPair) {
		relayAlone(t, pair.taskA, roombus.FaultSettings{DropSent: []roombus.Kind{roombus.KindRelay}})
		relayAlone(t, pair.taskB, roombus.FaultSettings{})
	})
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")
	awaitRelayRoom(t, pair.taskB, pair.artifactID)
	first := peerMarkdown(bob)
	before := storedRows(t, pair.database, pair.artifactID)
	read := len(pair.traceB.Statements())
	drain(pair.appendReleasesA)

	editAsBrowser(t, pair.taskA, pair.artifactID, alice, "First.\n\nSecond.\n\nThe dropped line.\n")
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	waitNote(t, pair.appendReleasesA, pair.artifactID, "the appender to return after queuing its dropped relay")
	afterRelaySends(t, pair)
	if got := peerMarkdown(bob); got != first {
		t.Fatalf("the dropped relay changed process B's browser to %q, want its old text %q", got, first)
	}
	if made := historyStatements(pair.traceB.Statements()[read:]); len(made) != 0 {
		t.Fatalf("process B read the history before the next edit could reveal the gap: %q", made)
	}
	relayAlone(t, pair.taskA, roombus.FaultSettings{})
	relays := tapRelays(t, pair)
	editAsBrowser(t, pair.taskA, pair.artifactID, alice, "First.\n\nSecond.\n\nThe dropped line.\n\nThe next line.\n")
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	relay := decodeRelay(t, testwait.Receive(t, "the next edit's relay", relays))
	if relay.First != uint64(before[len(before)-1].version+2) || len(relay.Updates) != 1 {
		t.Fatalf("the next relay starts at %d with %d updates, want the version after the lost append and one update", relay.First, len(relay.Updates))
	}
	awaitStoredText(t, pair, bob, "after a gap in the relayed versions")
	if made := historyStatements(pair.traceB.Statements()[read:]); len(made) == 0 {
		t.Fatal("process B read no stored history to repair the missing relay")
	}
	if got := storedRows(t, pair.database, pair.artifactID); len(got) != len(before)+2 {
		t.Fatalf("the lost relay and next append left versions %v, want two more than %v", rowVersions(got), rowVersions(before))
	}
}

func TestALargeRelayedBatchReachesTheOtherRoomThroughTheStore(t *testing.T) {
	t.Parallel()
	pair := newBusProcessPair(t, func(pair processPair) {
		relayAlone(t, pair.taskA, roombus.FaultSettings{})
		relayAlone(t, pair.taskB, roombus.FaultSettings{})
	})
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")
	awaitRelayRoom(t, pair.taskB, pair.artifactID)
	relays := tapRelays(t, pair)
	read := len(pair.traceB.Statements())
	before := storedRows(t, pair.database, pair.artifactID)
	paste := strings.Repeat("p", 2<<20)
	editAsBrowser(t, pair.taskA, pair.artifactID, alice, "First.\n\nSecond.\n\n"+paste+"\n")
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	relay := decodeRelay(t, testwait.Receive(t, "the head of the large paste", relays))
	if len(relay.Updates) != 0 || relay.First != 0 || relay.Head != uint64(before[len(before)-1].version+1) {
		t.Fatalf("the large paste relayed %d updates from version %d at head %d, want its committed head alone", len(relay.Updates), relay.First, relay.Head)
	}
	awaitStoredText(t, pair, bob, "after a paste beyond the bus's payload limit")
	if !strings.Contains(peerMarkdown(bob), paste) {
		t.Fatal("process B's browser holds no complete copy of the 2 MiB paste")
	}
	if made := historyStatements(pair.traceB.Statements()[read:]); len(made) == 0 {
		t.Fatal("process B read no stored history for the head-only relay")
	}
	if got := storedRows(t, pair.database, pair.artifactID); len(got) != len(before)+1 {
		t.Fatalf("one large append left versions %v, want one more than %v", rowVersions(got), rowVersions(before))
	}
}

func TestARelayedEditAfterADroppedPruneLoadsTheNewGeneration(t *testing.T) {
	t.Parallel()
	pair := newBusProcessPair(t, func(pair processPair) {
		relayAlone(t, pair.taskA, roombus.FaultSettings{})
		relayAlone(t, pair.taskB, roombus.FaultSettings{})
	})
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")
	awaitRelayRoom(t, pair.taskB, pair.artifactID)
	base := storedHead(t, pair.database, pair.artifactID)
	editAsBrowser(t, pair.taskA, pair.artifactID, alice, "First.\n\nSecond.\n\nThe obsolete branch.\n")
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	awaitStoredText(t, pair, bob, "before the prune")
	old := pair.taskB.srv.GetDoc(pair.artifactID)
	cursor := pair.taskB.cursorOf(old)
	through := cursor.heldThrough()
	if through != base+1 {
		t.Fatalf("the old room holds version %d, want the one appended version after %d", through, base)
	}
	read := len(pair.traceB.Statements())
	takeQueryOwner(t, pair.taskA, pair.artifactID)
	if err := pair.taskA.persistence.pgVersioned().PruneAfter(testwait.Context(t), pair.artifactID, persistence.Version(base), nil); err != nil {
		t.Fatalf("prune the obsolete branch: %v", err)
	}
	relayAlone(t, pair.taskA, roombus.FaultSettings{DropSent: []roombus.Kind{roombus.KindRelay}})
	writer := newProofHistory(t, 3891, storedUpdatesInOrder(t, pair.database, pair.artifactID)...)
	if _, err := pair.taskA.persistence.AppendUpdatesWithCredit(testwait.Context(t), pair.artifactID, []BrowserUpdate{{
		Update: writer.write("First.\n\nSecond.\n\nThe replacement branch.\n"), ContentChanged: true,
	}}); err != nil {
		t.Fatalf("regrow the history to the old cursor: %v", err)
	}
	afterRelaySends(t, pair)
	if pair.taskB.srv.GetDoc(pair.artifactID) != old || !strings.Contains(peerMarkdown(bob), "The obsolete branch.") {
		t.Fatal("process B lost its old room before the new generation's relay arrived")
	}
	if got := historyStatements(pair.traceB.Statements()[read:]); len(got) != 0 {
		t.Fatalf("process B learned of the prune through another path before its relay: %q", got)
	}
	relayAlone(t, pair.taskA, roombus.FaultSettings{})
	drain(pair.catchUpsB.decided)
	relays := tapRelays(t, pair)
	if _, err := pair.taskA.persistence.AppendUpdatesWithCredit(testwait.Context(t), pair.artifactID, []BrowserUpdate{{
		Update: writer.write("First.\n\nSecond.\n\nThe replacement branch.\n\nThe next edit.\n"), ContentChanged: true,
	}}); err != nil {
		t.Fatalf("append directly after the old cursor in the new generation: %v", err)
	}
	relay := decodeRelay(t, testwait.Receive(t, "the edit directly after the old cursor", relays))
	if relay.Generation != cursor.historyGeneration()+1 || relay.First != uint64(through+1) || len(relay.Updates) != 1 {
		t.Fatalf("the relay has generation %d, first version %d and %d updates; want new generation %d directly after old cursor %d",
			relay.Generation, relay.First, len(relay.Updates), cursor.historyGeneration()+1, through)
	}
	waitNote(t, pair.catchUpsB.decided, pair.artifactID, "the new generation's relay to be consumed")
	awaitCatchUpLane(t, pair.taskB)
	if pair.taskB.srv.GetDoc(pair.artifactID) == old {
		t.Fatalf("the new generation's contiguous relay kept the old room and its pruned text %q", peerMarkdown(bob))
	}
	requireEnds(t, bob, "the old room to close after a higher generation is relayed")
	reloaded := pair.openReader(t, pair.serverB, "bob")
	awaitStoredText(t, pair, reloaded, "after the new generation was loaded")
	if text := peerMarkdown(reloaded); strings.Contains(text, "The obsolete branch.") || !strings.Contains(text, "The replacement branch.") {
		t.Fatalf("process B reloaded %q, want the new generation without the pruned branch", text)
	}
	if got := storedRows(t, pair.database, pair.artifactID); got[len(got)-1].version != through+1 {
		t.Fatalf("the prune and two appends left versions %v, want a head at %d", rowVersions(got), through+1)
	}
}

func TestABusyRoomDoesNotBlockRelayedDeliveryToAnotherRoom(t *testing.T) {
	t.Parallel()
	pair := newBusProcessPair(t, func(pair processPair) {
		relayAlone(t, pair.taskA, roombus.FaultSettings{})
		relayAlone(t, pair.taskB, roombus.FaultSettings{})
	})
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")
	awaitRelayRoom(t, pair.taskB, pair.artifactID)
	other := pair
	other.artifactID = createDocument(t, pair.database, "# Other")
	seedServiceText(t, pair.taskA, other.artifactID, "Other room.\n")
	otherAlice := other.openReader(t, pair.serverA, "alice")
	otherBob := other.openReader(t, pair.serverB, "bob")
	awaitRelayRoom(t, pair.taskB, other.artifactID)
	instance := pair.taskB.instanceOf(pair.taskB.srv.GetDoc(pair.artifactID))
	if err := instance.catchUp.Acquire(testwait.Context(t), 1); err != nil {
		t.Fatalf("hold the busy room's catch-up: %v", err)
	}
	held := true
	testcleanup.Add(t, func() {
		if held {
			instance.catchUp.Release(1)
		}
	})

	editAsBrowser(t, pair.taskA, pair.artifactID, alice, "First.\n\nSecond.\n\nThe busy room's edit.\n")
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	editAsBrowser(t, pair.taskA, other.artifactID, otherAlice, "Other room.\n\nThe other room's edit.\n")
	waitForLandedAppends(t, pair.taskA, other.artifactID)
	awaitStoredText(t, other, otherBob, "while the first room's catch-up is held")
	if strings.Contains(peerMarkdown(bob), "The busy room's edit.") {
		t.Fatal("the busy room applied its relay while its catch-up lock was held")
	}
	instance.catchUp.Release(1)
	held = false
	awaitStoredText(t, pair, bob, "after the busy room's catch-up was released")
}

func TestADroppedRelayedDeliveryQueuesACatchUp(t *testing.T) {
	t.Parallel()
	pair := newBusProcessPair(t, func(pair processPair) {
		relayAlone(t, pair.taskA, roombus.FaultSettings{DropSent: []roombus.Kind{roombus.KindRelay}})
		relayAlone(t, pair.taskB, roombus.FaultSettings{})
	})
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")
	awaitRelayRoom(t, pair.taskB, pair.artifactID)
	before := peerMarkdown(bob)
	drain(pair.appendReleasesA)
	editAsBrowser(t, pair.taskA, pair.artifactID, alice, "First.\n\nSecond.\n\nThe overflowed line.\n")
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	waitNote(t, pair.appendReleasesA, pair.artifactID, "the appender to return after queuing its dropped relay")
	afterRelaySends(t, pair)
	if peerMarkdown(bob) != before {
		t.Fatal("the room was repaired before the relay-drop callback")
	}
	pair.taskB.RelayDropped(pair.artifactID)
	awaitStoredText(t, pair, bob, "after the receiver reported a dropped relay")
}

func TestAGuardedOrLandedUpdateIsRelayedAsItsHeadAlone(t *testing.T) {
	t.Parallel()
	pair := newBusProcessPair(t, func(pair processPair) {
		relayAlone(t, pair.taskA, roombus.FaultSettings{})
		relayAlone(t, pair.taskB, roombus.FaultSettings{DropReceived: []roombus.Kind{roombus.KindRelay}})
	})
	relays := tapRelays(t, pair)
	writer := newProofHistory(t, 3892, storedUpdatesInOrder(t, pair.database, pair.artifactID)...)
	update := writer.write("First.\n\nSecond.\n\nThe guarded line.\n")
	ranges, err := insertedRanges(update)
	if err != nil || len(ranges) == 0 {
		t.Fatalf("the guarded update has no inserted ranges: %v", err)
	}
	if _, _, err := pair.taskA.persistence.AppendGuardedUpdate(testwait.Context(t), pair.artifactID, update); err != nil {
		t.Fatalf("append the guarded update: %v", err)
	}
	guarded := decodeRelay(t, testwait.Receive(t, "the guarded append's head", relays))
	if guarded.First != 0 || len(guarded.Updates) != 0 {
		t.Fatalf("the guarded append relayed %d raw updates from version %d, want its head alone", len(guarded.Updates), guarded.First)
	}
	if count := guardedMarkerCount(t, pair.database, pair.artifactID); count == 0 {
		t.Fatal("the guarded append stored no guarded markers")
	}
	if _, err := pair.taskA.persistence.AppendUpdatesWithCredit(testwait.Context(t), pair.artifactID, []BrowserUpdate{{
		Update: update, ContentChanged: true, landed: ranges,
	}}); err != nil {
		t.Fatalf("append the judged landing: %v", err)
	}
	landed := decodeRelay(t, testwait.Receive(t, "the landing's head", relays))
	if landed.First != 0 || len(landed.Updates) != 0 || landed.Head != guarded.Head+1 {
		t.Fatalf("the landing relayed %d raw updates from version %d at head %d, want head %d alone", len(landed.Updates), landed.First, landed.Head, guarded.Head+1)
	}
	if count := guardedMarkerCount(t, pair.database, pair.artifactID); count != 0 {
		t.Fatalf("the landing left %d guarded markers, want none", count)
	}
	if stored := storedMarkdown(t, pair.database, pair.artifactID); !strings.Contains(stored, "The guarded line.") {
		t.Fatalf("the stored landing reads %q, want its judged text", stored)
	}
}
