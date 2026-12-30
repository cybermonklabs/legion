//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARebuildIsRefusedWhenItsQuestionToTheOtherProcessesDoesNotGetOut(t *testing.T) {
	t.Parallel()
	pair := newBusProcessPair(t, func(pair processPair) {
		setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true})
		setRoomFaults(t, pair.taskB, roombus.FaultSettings{RereadOff: true})
	})
	pair.taskA.roomAnswerWait = func() time.Duration { return roomQueryWait }
	if err := pair.taskB.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task B's room: %v", err)
	}
	closeDocumentRoom(t, pair.taskA, pair.artifactID)
	corruptStoredHistory(t, pair.database, pair.artifactID)
	head := storedHead(t, pair.database, pair.artifactID)
	takeQueryOwner(t, pair.taskB, pair.artifactID)
	if err := pair.taskA.roomFaults.Set(roombus.FaultSettings{RereadOff: true, DropSent: []roombus.Kind{roombus.KindOwner}}); err != nil {
		t.Fatal(err)
	}
	_, _, err := rebuildDocument(t, pair.taskA, pair.artifactID, nil)
	requireLiveRebuildRefusal(t, err, savedVersion(t, pair.database, pair.artifactID), roomOwnerUnanswered, askAfterTwoMinutes)
	if after := storedHead(t, pair.database, pair.artifactID); after != head {
		t.Errorf("the refused rebuild moved the head from %d to %d", head, after)
	}
	var update []byte
	if err := pair.database.Pool.QueryRow(context.Background(), `select update from doc_updates where artifact_id = $1`, pair.artifactID).Scan(&update); err != nil || !bytes.Equal(update, []byte{0xde, 0xad, 0xbe, 0xef}) {
		t.Errorf("the refused rebuild left the stored history %x (%v), want it as it stood", update, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestARebuildIsRefusedWhileAnotherProcessHoldsTheRoom(t *testing.T) {
	t.Parallel()
	pair := newBusProcessPair(t, func(pair processPair) {
		setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true})
		setRoomFaults(t, pair.taskB, roombus.FaultSettings{RereadOff: true})
	})
	database, artifactID := pair.database, pair.artifactID
	taskA, taskB := pair.taskA, pair.taskB
	seedServiceText(t, taskA, artifactID, "before\n")
	if err := taskA.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("close task A's room: %v", err)
	}
	takeQueryOwner(t, taskB, artifactID)
	if err := taskB.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load task B's room: %v", err)
	}
	corruptStoredHistory(t, database, artifactID)
	if taskA.srv.GetDoc(artifactID) != nil {
		t.Fatal("task A holds a room of the document, so its own check would refuse the rebuild")
	}
	head := storedHead(t, database, artifactID)
	saved := savedVersion(t, database, artifactID)

	_, _, err := rebuildDocument(t, taskA, artifactID, nil)
	requireLiveRebuildRefusal(t, err, saved, "is open in another Dispatch process", "Stop. Ask a person whether to rebuild the document after two minutes")
	if after := storedHead(t, database, artifactID); after != head {
		t.Fatalf("the refused rebuild moved the head from %d to %d", head, after)
	}
}

func TestARebuildRefusesABrowserHeardWithoutLocalOwnership(t *testing.T) {
	t.Parallel()
	for _, owner := range []string{"", uuid.NewString()} {
		name := "no owner"
		if owner != "" {
			name = "gone owner"
		}
		t.Run(name, func(t *testing.T) {
			pair := newBusProcessPair(t, func(pair processPair) {
				setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true})
				setRoomFaults(t, pair.taskB, roombus.FaultSettings{RereadOff: true})
			})
			ctx, room := testwait.Context(t), pair.artifactID
			if err := pair.taskA.Evict(ctx, room); err != nil {
				t.Fatalf("close task A's room: %v", err)
			}
			if err := pair.taskB.roomFaults.Set(roombus.FaultSettings{RereadOff: true, DropReceived: []roombus.Kind{roombus.KindQuery}}); err != nil {
				t.Fatal(err)
			}
			browser := pair.openReader(t, pair.serverB, "bob")
			setAwareness(t, browser, aliceClient, cursorOf("bob", 1))
			testwait.Eventually(t, "task A to hear task B's browser", func() bool {
				return pair.taskA.awarenessRelay.hearsRemote(room)
			})
			corruptStoredHistory(t, pair.database, room)
			if _, err := pair.database.Pool.Exec(ctx, `
				update doc_room_state set owner = nullif($2, '')::uuid, owner_fence = owner_fence + 1
				where artifact_id = $1
			`, room, owner); err != nil {
				t.Fatalf("set the document's owner: %v", err)
			}
			history := historyCountOf(t, pair.taskA, room)
			versions := savedVersionsOf(t, pair.taskA, room)
			if pair.taskA.srv.GetDoc(room) != nil {
				t.Fatal("task A holds a room, so its local-room check would refuse the rebuild")
			}

			_, _, err := rebuildDocument(t, pair.taskA, room, nil)

			requireLiveRebuildRefusal(t, err, savedVersion(t, pair.database, room), roomOpenElsewhere, askAfterTwoMinutes)
			if after := historyCountOf(t, pair.taskA, room); after != history {
				t.Fatalf("the refused rebuild changed the history from %+v to %+v", history, after)
			}
			if after := savedVersionsOf(t, pair.taskA, room); !maps.Equal(after, versions) {
				t.Fatalf("the refused rebuild changed the saved versions from %v to %v", versions, after)
			}
		})
	}
}

func TestARebuildRefusesWhenItsOwnerHearsABrowserElsewhere(t *testing.T) {
	t.Parallel()
	pair := newBusProcessPair(t, func(pair processPair) {
		setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true})
		setRoomFaults(t, pair.taskB, roombus.FaultSettings{RereadOff: true})
	})
	ctx, room := testwait.Context(t), pair.artifactID
	if err := pair.taskA.Evict(ctx, room); err != nil {
		t.Fatalf("close the owner's room: %v", err)
	}
	if err := pair.taskB.roomFaults.Set(roombus.FaultSettings{
		RereadOff:    true,
		DropReceived: []roombus.Kind{roombus.KindAwareness},
		DropLegacy:   []string{documentAwarenessChannel},
	}); err != nil {
		t.Fatal(err)
	}
	rooms := newBusRooms(t, pair.busServer.URL(), "process-c")
	other := newBusServiceOnClock(t, storetest.SecondProcess(t, pair.database), rooms, nil)
	setRoomFaults(t, other, roombus.FaultSettings{RereadOff: true})
	runRoomSync(t, newRoomSync(other))
	if err := other.roomFaults.Set(roombus.FaultSettings{RereadOff: true, DropReceived: []roombus.Kind{roombus.KindQuery}}); err != nil {
		t.Fatal(err)
	}
	browser := pair.openReader(t, newTestServer(t, other), "carol")
	setAwareness(t, browser, aliceClient, cursorOf("carol", 1))
	testwait.Eventually(t, "the owner to hear the browser on task C", func() bool {
		return pair.taskA.awarenessRelay.hearsRemote(room)
	})
	takeQueryOwner(t, pair.taskA, room)
	if pair.taskA.srv.GetDoc(room) != nil || pair.taskB.awarenessRelay.hearsRemote(room) {
		t.Fatal("the owner holds a room or the rebuilder hears the browser, so the owner's answer is not needed")
	}
	corruptStoredHistory(t, pair.database, room)
	history := historyCountOf(t, pair.taskB, room)
	versions := savedVersionsOf(t, pair.taskB, room)

	_, _, err := rebuildDocument(t, pair.taskB, room, nil)

	requireLiveRebuildRefusal(t, err, savedVersion(t, pair.database, room), roomOpenElsewhere, askAfterTwoMinutes)
	if after := historyCountOf(t, pair.taskB, room); after != history {
		t.Fatalf("the refused rebuild changed the history from %+v to %+v", history, after)
	}
	if after := savedVersionsOf(t, pair.taskB, room); !maps.Equal(after, versions) {
		t.Fatalf("the refused rebuild changed the saved versions from %v to %v", versions, after)
	}
}

func storeLatestVersion(t *testing.T, database *store.Store, artifactID, markdown string) *Service {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `update artifact_versions set markdown = $2 where artifact_id = $1`, artifactID, markdown); err != nil {
		t.Fatalf("store the latest version: %v", err)
	}
	service := New(Deps{Store: database, Persistence: &rebuildCaptureStore{VersionedStore: NewPgVersioned(database), invalid: true}, Rooms: roombus.None()})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	return service
}

// If this test fails because it is brittle, delete it.
func TestARebuildFromAVersionHoldingNewerContentIsRefusedAsNewerContent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before\n")
	newer := "before\n\n:::" + UnknownElementForTest + "{#newer-1}\nWritten by a newer build.\n:::\n"
	service := storeLatestVersion(t, database, artifactID, newer)
	_, _, err := rebuildDocument(t, service, artifactID, nil)
	if !errors.Is(err, ErrDocNewerContent) || errors.Is(err, ErrInvalidMarkdown) {
		t.Fatalf("rebuild from a version holding newer content: %v, want ErrDocNewerContent and not ErrInvalidMarkdown", err)
	}
	if !strings.Contains(err.Error(), UnknownElementForTest) {
		t.Errorf("the refusal %q does not name the element %q", err, UnknownElementForTest)
	}
}

//nolint:paralleltest // it stages a block in pmdoc's schema manifest for the whole process (pmdoc.UseStagedBlockForTest).
func TestARebuildFromAVersionHoldingAnElementThisBuildCannotCreateRestoresIt(t *testing.T) {
	restore, err := pmdoc.UseStagedBlockForTest("future", false)
	if err != nil {
		t.Fatalf("stage the future block as not creatable: %v", err)
	}
	testcleanup.Add(t, restore)
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before\n")
	staged := "before\n\n:::future{#future-1}\nBody.\n:::\n"
	service := storeLatestVersion(t, database, artifactID, staged)
	if _, _, err := rebuildDocument(t, service, artifactID, nil); err != nil {
		t.Fatalf("rebuild from a version holding an element this build cannot create: %v", err)
	}
	if text, err := service.Text(context.Background(), artifactID); err != nil || text != staged {
		t.Fatalf("the rebuilt document reads %q (%v), want the version's %q", text, err, staged)
	}
}
