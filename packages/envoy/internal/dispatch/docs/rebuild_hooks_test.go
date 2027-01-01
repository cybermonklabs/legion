//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func setLatestVersion(t *testing.T, database *store.Store, artifactID, markdown string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `update artifact_versions set markdown = $2 where artifact_id = $1`, artifactID, markdown); err != nil {
		t.Fatalf("store the latest version: %v", err)
	}
}

func storeLatestVersion(t *testing.T, database *store.Store, artifactID, markdown string) *Service {
	t.Helper()
	setLatestVersion(t, database, artifactID, markdown)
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
	given := "Given text.\n"
	for _, markdown := range []*string{nil, &given} {
		service := storeLatestVersion(t, database, artifactID, newer)
		_, _, err := rebuildDocument(t, service, artifactID, markdown)
		if !errors.Is(err, ErrDocNewerContent) || errors.Is(err, ErrInvalidMarkdown) {
			t.Fatalf("rebuild beside a version holding newer content, with given text %t: %v, want ErrDocNewerContent and not ErrInvalidMarkdown", markdown != nil, err)
		}
		for _, words := range []string{UnknownElementForTest, "can be rebuilt once a build that knows the element serves again"} {
			if !strings.Contains(err.Error(), words) {
				t.Errorf("with given text %t, the refusal %q does not say %q", markdown != nil, err, words)
			}
		}
		if strings.Contains(err.Error(), "Try again in one minute") {
			t.Errorf("with given text %t, the refusal %q says to try again in one minute", markdown != nil, err)
		}
	}
}

func TestARebuildThatLostToAnotherOneIsRefusedAndChangesNothing(t *testing.T) {
	t.Parallel()
	const sentence = "Words of the old history."
	for _, test := range []struct {
		name    string
		replace func(t *testing.T, database *store.Store, artifactID string)
	}{
		{"another process rebuilds the document", func(t *testing.T, database *store.Store, artifactID string) {
			other, held, _ := newUnloadableService(t, storetest.SecondProcess(t, database))
			held.broken.Store(true)
			if _, _, err := rebuildDocument(t, other, artifactID, nil); err != nil {
				t.Fatalf("rebuild the document in the other process: %v", err)
			}
		}},
		{"a new history stands at the same head", func(t *testing.T, database *store.Store, artifactID string) {
			stored, err := ReadRoomHead(context.Background(), database.Pool, artifactID)
			if err != nil {
				t.Fatalf("read the document's room head: %v", err)
			}
			replaceHistoryAtSameHead(t, database, artifactID, stored.Generation+1, stored.Head, sentence+"\n")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, sentence+"\n")
			appendUpdates(t, NewPgVersioned(database), artifactID, newProofHistory(t, 7).write(sentence+"\n"))
			service, held, _ := newUnloadableService(t, database)
			held.broken.Store(true)
			standing := func() (RoomHead, []historyRow, map[crdt.ClientID]struct{}) {
				head, err := ReadRoomHead(context.Background(), database.Pool, artifactID)
				if err != nil {
					t.Fatalf("read the document's room head: %v", err)
				}
				retired, err := readRetiredClients(context.Background(), database.Pool, artifactID)
				if err != nil {
					t.Fatalf("read the old history's clients: %v", err)
				}
				return head, storedHistory(t, database, artifactID), retired
			}
			var head RoomHead
			var history []historyRow
			var retired map[crdt.ClientID]struct{}
			held.afterSourceRead = func(RebuildSource) {
				test.replace(t, database, artifactID)
				head, history, retired = standing()
			}

			_, _, err := rebuildDocument(t, service, artifactID, nil)
			if !errors.Is(err, ErrDocumentLive) || !strings.Contains(err.Error(), "changed while it was being rebuilt") {
				t.Fatalf("the rebuild that lost answered %v, want ErrDocumentLive, because the document changed meanwhile", err)
			}
			headAfter, historyAfter, retiredAfter := standing()
			if headAfter != head || !slices.EqualFunc(historyAfter, history, historyRow.equal) || !maps.Equal(retiredAfter, retired) {
				t.Fatalf("the rebuild that lost left the document at %+v with %d updates and the old clients %v, want %+v, %d and %v as the winner left them",
					headAfter, len(historyAfter), retiredAfter, head, len(history), retired)
			}
			requireOnce(t, "the document", storedMarkdown(t, database, artifactID), sentence)
		})
	}
}

func TestARebuildFromStoredUpdatesGoesOnBesideASavedVersionHoldingNewerContent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "One.\n")
	first, second, _ := sourceUpdates(t)
	appendUpdates(t, NewPgVersioned(database), artifactID, first, second)
	setLatestVersion(t, database, artifactID, "One.\n\n:::"+UnknownElementForTest+"{#newer-1}\nWritten by a newer build.\n:::\n")
	service, held, _ := newUnloadableService(t, database)
	held.broken.Store(true)
	saved := savedVersionsOf(t, service, artifactID)

	report, _, err := rebuildDocument(t, service, artifactID, nil)
	if err != nil {
		t.Fatalf("rebuild from stored updates this build knows whole: %v", err)
	}
	requireSource(t, report, FromStoredUpdates, 1)
	if text, err := service.Text(context.Background(), artifactID); err != nil || text != "One.\n\nTwo.\n" {
		t.Fatalf("the rebuilt document reads %q (%v), want what its stored updates held", text, err)
	}
	if after := savedVersionsOf(t, service, artifactID); !maps.Equal(after, saved) {
		t.Fatalf("the rebuild left the versions %v, want %v", after, saved)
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

func TestARebuildFromGivenTextKeepsAFieldThatTheDocumentHoldsAndThisBuildDoesNotCreate(t *testing.T) {
	t.Parallel()
	const held = ":::plan_task{#build role=\"builder\"}\nBuild it.\n:::\n"
	if _, _, _, err := pmdoc.ParseWritten(held, nil); err == nil {
		t.Fatal("this build creates a task's role, so the rebuild below proves nothing")
	}
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before\n")
	service := storeLatestVersion(t, database, artifactID, held)
	given := held + "\nRebuilt.\n"
	if _, _, err := rebuildDocument(t, service, artifactID, &given); err != nil {
		t.Fatalf("rebuild the document from text that holds its field: %v", err)
	}
	if text, err := service.Text(context.Background(), artifactID); err != nil || text != given {
		t.Errorf("the rebuilt document reads %q (%v), want %q", text, err, given)
	}
}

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

	registerProcess(t, database, taskA.buildCommit+"-next")
	_, _, err = rebuildDocument(t, taskA, artifactID, nil)
	requireLiveRebuildRefusal(t, err, saved, roomOpenElsewhere, askAfterDeploy)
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

func TestARebuildClosesThePageThatAnotherProcessHoldsOpen(t *testing.T) {
	t.Parallel()
	const typed = "Typed after the rebuild."
	for _, test := range []struct {
		name  string
		from  RebuildFrom
		types bool
	}{
		{"the text comes from the saved version", FromSavedVersion, false},
		{"the text comes from the saved version, every signal is lost, and the page types", FromSavedVersion, true},
		{"the text comes from the stored updates, every signal is lost, and the page types", FromStoredUpdates, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			held := &unloadableStore{}
			pair := newBusProcessPair(t, func(pair processPair) {
				setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true})
				setRoomFaults(t, pair.taskB, roombus.FaultSettings{RereadOff: true})
				held.VersionedStore = pair.taskA.persistence
				pair.taskA.persistence = held
			})
			ctx, room := testwait.Context(t), pair.artifactID
			if err := pair.taskA.Evict(ctx, room); err != nil {
				t.Fatalf("close task A's room: %v", err)
			}
			page := pair.openReader(t, pair.serverB, "bob")
			takeQueryOwner(t, pair.taskA, room)
			if test.from == FromStoredUpdates {
				held.broken.Store(true)
			} else {
				corruptStoredHistory(t, pair.database, room)
			}
			if test.types {
				if err := pair.taskB.roomFaults.Set(roombus.FaultSettings{
					RereadOff:    true,
					DropReceived: []roombus.Kind{roombus.KindRelay, roombus.KindSignal},
				}); err != nil {
					t.Fatal(err)
				}
			}

			report, _, err := rebuildDocument(t, pair.taskA, room, nil)
			if err != nil || report.Source != test.from {
				t.Fatalf("rebuild on task A while task B holds a page that announced nothing: %+v, %v, want the text of %s", report, err, test.from)
			}
			if test.types {
				if _, err := page.Send(typeParagraph(page.Doc, typed)); err != nil {
					t.Fatalf("type on the page: %v", err)
				}
			}
			requireEnds(t, page, "its document was rebuilt on task A")

			requireClosedAsRebuilt(t, joinPage(t, pair.serverB.URL, room, page.Doc))
			text, err := pair.taskB.Text(ctx, room)
			if err != nil {
				t.Fatalf("read the rebuilt document on task B: %v", err)
			}
			for _, sentence := range []string{"First.", "Second."} {
				requireOnce(t, "the rebuilt document", text, sentence)
			}
			if strings.Contains(text, typed) {
				t.Fatalf("the rebuilt document holds an edit of the replaced history:\n%s", text)
			}
		})
	}
}
