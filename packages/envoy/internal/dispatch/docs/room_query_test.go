package docs

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newQueryProcesses(t *testing.T) processPair {
	t.Helper()
	pair := newSeededProcessPair(t, lostEditDocument)
	pair.runRoomSync(t)
	if err := pair.taskB.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task B's room: %v", err)
	}
	return pair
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

func (pair processPair) shareOfB(t *testing.T) roombus.Answer {
	t.Helper()
	answers, err := pair.taskA.askRoomOwner(testwait.Context(t), roomowner.Standing{Room: pair.artifactID, Owner: pair.taskB.processID}, roombus.QueryShare)
	if err != nil || len(answers) != 1 || answers[0].Process != pair.taskB.processID || !answers[0].Holds {
		t.Fatalf("task B answered task A's share query with %+v, %v, want one answer from its room", answers, err)
	}
	return answers[0]
}

func storedDocumentWith(t *testing.T, database *store.Store, artifactID string, updates ...[]byte) string {
	t.Helper()
	loaded, err := NewPgVersioned(database).Load(context.Background(), artifactID)
	if err != nil {
		t.Fatal(err)
	}
	doc := newDocumentCopy()
	for _, update := range append([][]byte{loaded.Update}, updates...) {
		if len(update) > 0 {
			if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	tree, err := treeOf(doc)
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := renderTree(tree)
	if err != nil {
		t.Fatal(err)
	}
	return markdown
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
	pair.heldEditOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, "Bob's first paragraph.\n"))
	defer pair.gateB.release()
	editAsPeer(t, pair.taskB, pair.artifactID, appendBlocks(t, "Bob's second paragraph.\n"))
	shared := storedDocumentWith(t, pair.database, pair.artifactID, pair.shareOfB(t).Updates)
	for _, paragraph := range []string{"Bob's first paragraph.", "Bob's second paragraph."} {
		if !strings.Contains(shared, paragraph) {
			t.Fatalf("shared state omitted %q: %s", paragraph, shared)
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

func TestALiveWriteDoesNotWaitForTheOtherProcessesHeldAppend(t *testing.T) {
	t.Parallel()
	pair := newQueryProcesses(t)
	pair.heldEditOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, "Bob's held paragraph.\n"))
	defer pair.gateB.release()
	if _, err := joinedApplyOps(pair.taskA, pair.artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "Agent's paragraph."}}, lostEditAgent, nil); err != nil {
		t.Fatal(err)
	}
	if text := storedMarkdown(t, pair.database, pair.artifactID); !strings.Contains(text, "Agent's paragraph.") || strings.Contains(text, "Bob's held paragraph.") {
		t.Fatalf("write did not finish while B's append stayed held: %q", text)
	}
	pair.gateB.release()
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	for _, paragraph := range []string{"Agent's paragraph.", "Bob's held paragraph."} {
		if count := strings.Count(storedMarkdown(t, pair.database, pair.artifactID), paragraph); count != 1 {
			t.Fatalf("stored %q %d times", paragraph, count)
		}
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

func committedEdit(t *testing.T, service *Service, artifactID string, op model.EditOp) (lost []int, verdict bool) {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{op}, lostEditAgent, nil); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return ledger.LostOps(artifactID)
}

func withoutFirstTopLevelBlock(tree *pmdoc.Node) *pmdoc.Node {
	return &pmdoc.Node{Type: tree.Type, Attrs: tree.Attrs, Children: slices.Clone(tree.Children[1:])}
}

func TestAColdWritesVersionIsNotRacedByTheOtherProcessesAppend(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	taskA, _ := newTestServiceInstance(t, database)
	taskB, _ := newTestServiceInstance(t, storetest.SecondProcess(t, database))
	seedServiceText(t, taskA, artifactID, lostEditDocument)
	if err := taskB.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatal(err)
	}
	waitForLandedAppends(t, taskB, artifactID)
	edit := startEditInFlight(t, taskA, artifactID, model.EditOp{Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph, by the agent."})
	taskB.addConnection(artifactID, 1, model.Actor{Kind: "user", ID: "bob"})
	if err := browserStyleWrite(taskB, artifactID, replaceRun("Bravo paragraph.", "Bravo paragraph, by bob."), make(chan struct{})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, roomWait(t), "bob's append to queue on the document lock", func() bool { return waitingAdvisoryLocks(t, database) > 0 })
	if _, err := taskA.NamedVersion(edit.ctx, artifactID, "both", lostEditAgent); err != nil {
		t.Fatal(err)
	}
	if err := edit.ledger.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	markdown, _ := latestVersionOf(t, database, artifactID)
	if !strings.Contains(markdown, "by the agent") || strings.Contains(markdown, "by bob") {
		t.Fatalf("cold version includes B's waiting append: %q", markdown)
	}
	waitForLandedAppends(t, taskB, artifactID)
	text := storedMarkdown(t, database, artifactID)
	if !strings.Contains(text, "by bob") || !strings.Contains(text, "by the agent") {
		t.Fatalf("stored text lost one writer: %q", text)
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
