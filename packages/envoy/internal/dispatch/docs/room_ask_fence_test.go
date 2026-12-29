package docs

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func ownerQueryProcesses(t *testing.T) processPair {
	t.Helper()
	database := storetest.Open(t)
	room := createDocument(t, database, "# First")
	_, url := testnats.Start(t)
	roomsA, roomsB := newBusRooms(t, url, "owner"), newBusRooms(t, url, "asker")
	a := newBusServiceOnClock(t, database, roomsA, nil)
	b := newBusServiceOnClock(t, storetest.SecondProcess(t, database), roomsB, nil)
	a.roomQueries.wait, b.roomQueries.wait = roomWait(t), roomWait(t)
	seedServiceText(t, a, room, "First.\n")
	settleCurrentGeneration(t, a, room)
	if err := a.Evict(testwait.Context(t), room); err != nil {
		t.Fatalf("evict the owner's room: %v", err)
	}
	takeQueryOwner(t, a, room)
	ctx, stop := context.WithCancel(testwait.Context(t))
	ended := make(chan error, 1)
	go func() { ended <- a.roomBus.Run(ctx, a) }()
	testcleanup.Add(t, func() {
		stop()
		if err := testwait.Receive(t, "the owner's room bus to stop", ended); err != nil {
			t.Errorf("stop the owner's room bus: %v", err)
		}
	})
	testwait.Eventually(t, "the owner to answer on its room bus", func() bool {
		return b.roomBus.Probe(testwait.Context(t), a.processID) == nil
	})
	return processPair{database: database, artifactID: room, taskA: a, taskB: b, roomsA: roomsA, roomsB: roomsB}
}

func queryStanding(t *testing.T, pair processPair) roomowner.Standing {
	t.Helper()
	standing, err := roomowner.Read(testwait.Context(t), pair.database.Pool, pair.artifactID)
	if err != nil {
		t.Fatalf("read the queried ownership: %v", err)
	}
	return standing
}

func sendOwnerQuestion(t *testing.T, pair processPair, body []byte) roombus.Answer {
	t.Helper()
	subject, err := envoybus.RoomSubject(pair.taskA.processID, string(roombus.KindOwner))
	if err != nil {
		t.Fatal(err)
	}
	var answer roombus.Answer
	var decoded error
	_, err = pair.roomsB.Request(testwait.Context(t), subject, body, envoybus.QueueBound{Messages: 1, Bytes: 64 << 10}, func(message envoybus.RoomMessage) bool {
		decoded = json.Unmarshal(message.Data, &answer)
		return true
	})
	if err != nil || decoded != nil {
		t.Fatalf("ask the owner: request %v, answer %v", err, decoded)
	}
	if answer.Process != pair.taskA.processID {
		t.Fatalf("answer process = %q, want the owner %q", answer.Process, pair.taskA.processID)
	}
	return answer
}

func TestAHoldsQuestionCannotReleaseANewerClaim(t *testing.T) {
	t.Parallel()
	for _, delivered := range []bool{false, true} {
		name := "first handled after a newer claim"
		if delivered {
			name = "handled again after a newer claim"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pair := ownerQueryProcesses(t)
			before := queryStanding(t, pair)
			body, err := json.Marshal(roombus.Query{ID: "earlier-question", Sender: pair.taskB.processID, Room: pair.artifactID, Kind: roombus.QueryHolds, Owner: before.Owner, Fence: before.Fence})
			if err != nil {
				t.Fatal(err)
			}
			if delivered {
				answer := sendOwnerQuestion(t, pair, body)
				if answer.ID != "earlier-question" || answer.Holds || answer.HearsRemote {
					t.Fatalf("the first holds answer = %+v, want the matching empty room", answer)
				}
			} else if err := pair.taskA.roomOwners.Release(testwait.Context(t), pair.database.Pool, pair.artifactID); err != nil {
				t.Fatal(err)
			}
			if standing := queryStanding(t, pair); standing.Owner != "" || pair.taskA.roomOwners.Owns(pair.artifactID) {
				t.Fatalf("the original ownership remains: %+v", standing)
			}
			takeQueryOwner(t, pair.taskA, pair.artifactID)
			current := queryStanding(t, pair)
			if current.Owner != before.Owner || current.Fence <= before.Fence {
				t.Fatalf("new ownership = %+v, want %q after fence %d", current, before.Owner, before.Fence)
			}
			answer := sendOwnerQuestion(t, pair, body)
			if answer.ID != "earlier-question" {
				t.Fatalf("the old question's answer = %+v", answer)
			}
			if after := queryStanding(t, pair); after != current || !pair.taskA.roomOwners.Owns(pair.artifactID) {
				t.Fatalf("the old question changed ownership from %+v to %+v", current, after)
			}
			answers, err := pair.taskB.askRoomOwner(testwait.Context(t), current, roombus.QueryHolds)
			if err != nil || len(answers) != 1 || answers[0].holds {
				t.Fatalf("the current fence's holds answers = %+v, %v", answers, err)
			}
			if after := queryStanding(t, pair); after.Owner != "" || after.Fence != current.Fence || pair.taskA.roomOwners.Owns(pair.artifactID) {
				t.Fatalf("the current question left ownership %+v, want fence %d released", after, current.Fence)
			}
		})
	}
}

func TestAHoldsQuestionWithoutAFencePreservesOwnership(t *testing.T) {
	t.Parallel()
	pair := ownerQueryProcesses(t)
	before := queryStanding(t, pair)
	body, err := json.Marshal(map[string]any{
		"id": "legacy-question", "s": pair.taskB.processID, "r": pair.artifactID,
		"k": "holds", "o": pair.taskA.processID,
	})
	if err != nil {
		t.Fatal(err)
	}
	answer := sendOwnerQuestion(t, pair, body)
	if answer.ID != "legacy-question" || answer.Holds || answer.HearsRemote {
		t.Fatalf("the legacy holds answer = %+v, want the matching empty room", answer)
	}
	if after := queryStanding(t, pair); after != before || !pair.taskA.roomOwners.Owns(pair.artifactID) {
		t.Fatalf("the question without a fence changed ownership from %+v to %+v", before, after)
	}
}

func TestAHoldsQuestionKeepsALoadingOwnersClaim(t *testing.T) {
	t.Parallel()
	pair := ownerQueryProcesses(t)
	before := queryStanding(t, pair)
	let, loaded := holdRoomLoad(t, pair.taskA, pair.artifactID)
	defer let()
	if pair.taskA.srv.GetDoc(pair.artifactID) != nil || !pair.taskA.roomHeld(pair.artifactID) {
		t.Fatal("the owner is not holding a loading room")
	}
	answers, err := pair.taskB.askRoomOwner(testwait.Context(t), before, roombus.QueryHolds)
	if err != nil || len(answers) != 1 || !answers[0].holds {
		t.Fatalf("the loading owner's holds answers = %+v, %v", answers, err)
	}
	if after := queryStanding(t, pair); after != before || !pair.taskA.roomOwners.Owns(pair.artifactID) {
		t.Fatalf("the loading owner changed from %+v to %+v", before, after)
	}
	let()
	if err := testwait.Receive(t, "the owner's room to finish loading", loaded); err != nil {
		t.Fatal(err)
	}
}
