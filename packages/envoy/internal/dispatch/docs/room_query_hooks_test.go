//go:build testhooks

package docs

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestALostWriteNamesTheParticipantsOfEveryProcess(t *testing.T) {
	t.Parallel()
	pair := newBusProcessPair(t, func(pair processPair) {
		setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true})
		setRoomFaults(t, pair.taskB, roombus.FaultSettings{RereadOff: true})
	})
	seedServiceText(t, pair.taskA, pair.artifactID, lostEditDocument)
	takeQueryOwner(t, pair.taskB, pair.artifactID)
	alice, bob := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "user", ID: "bob"}
	if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatal(err)
	}
	if err := pair.taskB.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatal(err)
	}
	pair.taskA.addConnection(pair.artifactID, 1, alice)
	pair.taskB.addConnection(pair.artifactID, 2, bob)
	pair.taskB.addConnection(pair.artifactID, 3, lostEditAgent)
	edit := startEditInFlight(t, pair.taskA, pair.artifactID, model.EditOp{Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph edited."})
	pair.heldEditOnB(t, 4, bob, withoutTopLevelBlock("Alpha paragraph."))
	defer pair.gateB.release()
	_, err := pair.taskA.NamedVersion(edit.ctx, pair.artifactID, "the agent's version", lostEditAgent)
	var lost *ErrEditLost
	if !errors.As(err, &lost) || !reflect.DeepEqual(lost.Ops, []int{0}) || !reflect.DeepEqual(lost.Participants, []model.Actor{alice, bob}) {
		t.Fatalf("lost-write judgement = %v, want operation 0 and alice/bob", err)
	}
	edit.ledger.Discard()
	if err := edit.tx.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	pair.gateB.release()
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	if text := storedMarkdown(t, pair.database, pair.artifactID); strings.Contains(text, "Alpha") {
		t.Fatalf("refused agent write survived bob's delete: %q", text)
	}
}

func TestALostWriteUsesTheShareReceivedBeforeItsOwnerTimesOut(t *testing.T) {
	t.Parallel()
	pair := newBusProcessPair(t, func(pair processPair) {
		setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true})
		setRoomFaults(t, pair.taskB, roombus.FaultSettings{RereadOff: true})
	})
	seedServiceText(t, pair.taskA, pair.artifactID, lostEditDocument)
	if err := pair.taskB.warmLiveDocument(testwait.Context(t), pair.artifactID); err != nil {
		t.Fatal(err)
	}
	c := newBusServiceOnClock(t, storetest.SecondProcess(t, pair.database), newBusRooms(t, pair.busServer.URL(), "silent-owner-c"), nil)
	setRoomFaults(t, c, roombus.FaultSettings{RereadOff: true})
	runRoomSync(t, newRoomSync(c))
	testwait.Eventually(t, "C to answer before it becomes silent", func() bool {
		return pair.taskA.roomBus.Probe(testwait.Context(t), c.processID) == nil
	})
	takeQueryOwner(t, c, pair.artifactID)
	if err := c.roomFaults.Set(roombus.FaultSettings{RereadOff: true, DropReceived: []roombus.Kind{roombus.KindOwner}}); err != nil {
		t.Fatal(err)
	}
	pair.taskA.roomAnswerWait = func() time.Duration { return roomQueryWait }
	edit := startEditInFlight(t, pair.taskA, pair.artifactID, model.EditOp{Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph edited."})
	bob := model.Actor{Kind: "user", ID: "bob"}
	pair.heldEditOnB(t, 4, bob, withoutTopLevelBlock("Alpha paragraph."))
	defer pair.gateB.release()
	_, err := pair.taskA.NamedVersion(edit.ctx, pair.artifactID, "the agent's version", lostEditAgent)
	var lost *ErrEditLost
	if !errors.As(err, &lost) || !reflect.DeepEqual(lost.Ops, []int{0}) || !reflect.DeepEqual(lost.Participants, []model.Actor{bob}) {
		t.Fatalf("judgement after C's deadline = %v, want operation 0 lost to bob's shared delete", err)
	}
	edit.ledger.Discard()
	if err := edit.tx.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	pair.gateB.release()
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
}

func TestABackgroundShareReturnsMergedUpdatesWhenItsTurnIsCanceled(t *testing.T) {
	t.Parallel()
	pair := newSeededProcessPair(t, lostEditDocument)
	service, room := pair.taskB, pair.artifactID
	if err := service.warmLiveDocument(t.Context(), room); err != nil {
		t.Fatalf("load the room that will answer the share: %v", err)
	}
	const first = "Bob's first unappended paragraph."
	const second = "Bob's second unappended paragraph."
	pair.heldEditOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, first+"\n"))
	finishEdit := holdPeerEdit(t, service, room, &service.beforeObserveUpdate, appendBlocks(t, second+"\n"))
	defer finishEdit()

	turn, cancel := context.WithCancel(t.Context())
	defer cancel()
	cancelOnDelivery := func(name string, _ *roomCursor, seq uint64, _ crdt.LoggedUpdate, _ *commitNote) {
		if name == room && seq != 0 {
			cancel()
		}
	}
	service.commitHooks.afterClassDelivered.Store(&cancelOnDelivery)
	updates, err := service.backgroundRoomShare(turn, room)
	service.commitHooks.afterClassDelivered.Store(nil)
	if !errors.Is(turn.Err(), context.Canceled) {
		t.Fatal("the share did not drain the held edit and cancel its turn")
	}
	stored := storedMarkdown(t, pair.database, room)
	shared := storedDocumentWith(t, pair.database, room, updates)
	for _, paragraph := range []string{first, second} {
		if strings.Contains(stored, paragraph) || !strings.Contains(shared, paragraph) {
			t.Fatalf("want %q absent from stored text and present after applying the share; stored %q, with share %q", paragraph, stored, shared)
		}
	}
	if err != nil {
		t.Fatalf("share returned both unappended paragraphs but reported %v; want no error", err)
	}
}

func newShareProcesses(t *testing.T) processPair {
	t.Helper()
	pair := newBusProcessPair(t)
	seedServiceText(t, pair.taskA, pair.artifactID, lostEditDocument)
	if err := pair.taskB.warmLiveDocument(testwait.Context(t), pair.artifactID); err != nil {
		t.Fatalf("load task B's room: %v", err)
	}
	return pair
}

func TestAShareReturnsTheOtherProcessesInFlightAppend(t *testing.T) {
	t.Parallel()
	pair := newShareProcesses(t)
	bob := model.Actor{Kind: "user", ID: "bob"}
	paragraph := "Bob's long paragraph " + strings.Repeat("with many words ", 1200) + "ends."
	pair.heldEditOnB(t, 1, bob, appendBlocks(t, paragraph+"\n"))
	defer pair.gateB.release()
	share := pair.shareOfB(t)
	if share.TooLarge || len(share.Updates) < len(paragraph) || !reflect.DeepEqual(share.Actors, []model.Actor{bob}) {
		t.Fatalf("task B shared %+v, want bob and his whole paragraph", share)
	}
	if text := storedMarkdown(t, pair.database, pair.artifactID); strings.Contains(text, "Bob's long paragraph") {
		t.Fatal("the share stored the held append")
	}
	if text := storedDocumentWith(t, pair.database, pair.artifactID, share.Updates); !strings.Contains(text, paragraph) {
		t.Fatalf("the share lost bob's paragraph: %q", text)
	}
	pair.gateB.release()
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	if count := strings.Count(storedMarkdown(t, pair.database, pair.artifactID), "Bob's long paragraph"); count != 1 {
		t.Fatalf("stored bob's paragraph %d times, want once", count)
	}
}

func TestAShareHoldsEveryQueuedUpdateOfAPendingBatch(t *testing.T) {
	t.Parallel()
	pair := newShareProcesses(t)
	replacing := func(paragraph, typed string) func(*pmdoc.Node) *pmdoc.Node {
		return func(tree *pmdoc.Node) *pmdoc.Node {
			return appendBlocks(t, typed+"\n")(withoutTopLevelBlock(paragraph)(tree))
		}
	}
	pair.heldEditOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, replacing("Alpha paragraph.", "Bob's first paragraph."))
	defer pair.gateB.release()
	editAsPeer(t, pair.taskB, pair.artifactID, replacing("Bravo paragraph.", "Bob's second paragraph."))
	shared := storedDocumentWith(t, pair.database, pair.artifactID, pair.shareOfB(t).Updates)
	for paragraph, stands := range map[string]bool{
		"Alpha paragraph.": false, "Bravo paragraph.": false, "Bob's first paragraph.": true, "Bob's second paragraph.": true,
	} {
		if strings.Contains(shared, paragraph) != stands {
			t.Errorf("the stored document with task B's share holds %q: %t, want %t as bob left it: %s", paragraph, !stands, stands, shared)
		}
	}
	pair.gateB.release()
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	instance := pair.taskB.instanceOf(pair.taskB.srv.GetDoc(pair.artifactID))
	if instance == nil || len(instance.unstoredUpdates()) != 0 {
		t.Fatal("the stored batch remains listed as unstored")
	}
	for _, paragraph := range []string{"Bob's first paragraph.", "Bob's second paragraph."} {
		if count := strings.Count(storedMarkdown(t, pair.database, pair.artifactID), paragraph); count != 1 {
			t.Fatalf("stored %q %d times, want once", paragraph, count)
		}
	}
}

func TestAShareTooLargeForOneQueryAnswersTooLarge(t *testing.T) {
	t.Parallel()
	pair := newShareProcesses(t)
	pair.heldEditOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, strings.Repeat("Bob's huge paragraph. ", 4000)+"\n"))
	defer pair.gateB.release()
	if share := pair.shareOfB(t); !share.TooLarge || len(share.Updates) != 0 {
		t.Fatalf("task B shared %+v, want too large without updates", share)
	}
}

func TestALostWriteUsesAValidShareAfterAnInvalidShare(t *testing.T) {
	t.Parallel()
	pair := newShareProcesses(t)
	edit := startEditInFlight(t, pair.taskA, pair.artifactID, model.EditOp{Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph edited."})
	bob := model.Actor{Kind: "user", ID: "bob"}
	pair.heldEditOnB(t, 4, bob, withoutTopLevelBlock("Alpha paragraph."))
	defer pair.gateB.release()
	share := pair.shareOfB(t)
	write := joinedLiveWrite(edit.ctx, pair.artifactID)
	if write == nil || write.loss == nil || write.fork == nil {
		t.Fatal("the edit has no fork and loss check to judge against the shares")
	}
	if lost, err := write.loss.lost(write.fork); err != nil || len(lost) != 0 {
		t.Fatalf("the edit before the shares lost %v (%v), want its text intact", lost, err)
	}
	answers := []roombus.Answer{{Process: "invalid-share", Updates: []byte{0xff}}, share}
	lost, err := lostWithSharedUpdates(pair.taskA.logger, pair.artifactID, write.loss, write.fork, answers)
	if err != nil || !reflect.DeepEqual(lost, []int{0}) {
		t.Fatalf("the shares lost %v (%v), want operation 0 removed by the valid share after the invalid one", lost, err)
	}
	if lost, err := write.loss.lost(write.fork); err != nil || len(lost) != 0 {
		t.Fatalf("judging the shares changed the edit's fork: lost %v (%v), want its text intact", lost, err)
	}
}

func TestAPublishedWritesLossIsJudgedWithoutWaitingForAnotherProcess(t *testing.T) {
	t.Parallel()
	pair := newQueryProcesses(t)
	pair.taskA.afterLiveCommit = func(string) {
		pair.heldEditOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, withoutFirstTopLevelBlock)
	}
	defer pair.gateB.release()
	lost, verdict := committedEdit(t, pair.taskA, pair.artifactID, model.EditOp{Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph, extended."})
	if !verdict || len(lost) != 0 {
		t.Fatalf("published lost ops = %v, verdict %t; want stored text judged before B's held delete", lost, verdict)
	}
	pair.gateB.release()
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	if text := storedMarkdown(t, pair.database, pair.artifactID); strings.Contains(text, "Alpha") {
		t.Fatalf("B's delete was not stored after release: %q", text)
	}
}
