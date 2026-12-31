//go:build testhooks

package docs

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
	pair.taskA.roomQueries.wait = roomQueryWait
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
