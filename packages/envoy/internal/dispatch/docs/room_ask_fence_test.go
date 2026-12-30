//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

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
	return ownerQueryProcessesHearing(t, func(owner *Service) roombus.Receiver { return owner })
}

func ownerQueryProcessesHearing(t *testing.T, receiverOf func(owner *Service) roombus.Receiver) processPair {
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
	receiver := receiverOf(a)
	go func() { ended <- a.roomBus.Run(ctx, receiver) }()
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

type ownerAnswer struct {
	roombus.Answer
	Refused bool `json:"refused"`
}

func ownerSubject(t *testing.T, pair processPair) string {
	t.Helper()
	subject, err := envoybus.RoomSubject(pair.taskA.processID, string(roombus.KindOwner))
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

func sendOwnerQuestion(t *testing.T, pair processPair, body []byte) ownerAnswer {
	t.Helper()
	var answer ownerAnswer
	var decoded error
	_, err := pair.roomsB.Request(testwait.Context(t), ownerSubject(t, pair), body, envoybus.QueueBound{Messages: 1, Bytes: 64 << 10}, func(message envoybus.RoomMessage) bool {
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

const stallingQuestion = "stalls-the-owner"

type stalledOwner struct {
	*Service
	entered, released chan struct{}
}

func (o *stalledOwner) Queried(ctx context.Context, query roombus.Query) (roombus.Answer, bool) {
	if query.ID != stallingQuestion {
		return o.Service.Queried(ctx, query)
	}
	o.entered <- struct{}{}
	<-o.released
	return roombus.Answer{}, false
}

func (o *stalledOwner) fillQueue(t *testing.T, pair processPair) (empty func()) {
	t.Helper()
	release := sync.OnceFunc(func() { close(o.released) })
	testcleanup.Add(t, release)
	subject := ownerSubject(t, pair)
	send := func(query roombus.Query) {
		t.Helper()
		body, err := json.Marshal(query)
		if err == nil {
			err = pair.roomsB.Publish(subject, body)
		}
		if err != nil {
			t.Fatalf("send the owner a question: %v", err)
		}
	}
	probe := func() error {
		return pair.taskB.roomBus.Probe(testwait.Context(t), pair.taskA.processID)
	}
	send(roombus.Query{ID: stallingQuestion, Sender: pair.taskB.processID})
	testwait.Receive(t, "the owner to stall on a question", o.entered)
	ignored := roombus.Query{Sender: pair.taskA.processID}
	testwait.Eventually(t, "the owner's full queue to refuse a question", func() bool {
		for range 256 {
			send(ignored)
		}
		return errors.Is(probe(), roombus.ErrRefused)
	})
	return func() {
		release()
		testwait.Eventually(t, "the owner to empty its queue", func() bool { return probe() == nil })
	}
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

func TestARepeatedHoldsQuestionReleasesNothing(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		occupy  func(t *testing.T, pair processPair, owner *stalledOwner) (leave func())
		refused bool
	}{
		{"first judged while the owner's room was loading", func(t *testing.T, pair processPair, _ *stalledOwner) func() {
			let, loaded := holdRoomLoad(t, pair.taskA, pair.artifactID)
			return func() {
				let()
				if err := testwait.Receive(t, "the owner's room to finish loading", loaded); err != nil {
					t.Fatal(err)
				}
				if err := pair.taskA.Evict(testwait.Context(t), pair.artifactID); err != nil {
					t.Fatalf("evict the owner's loaded room: %v", err)
				}
			}
		}, false},
		{"first judged while a browser was on another process", func(t *testing.T, pair processPair, _ *stalledOwner) func() {
			browser := pair.openReader(t, newTestServer(t, pair.taskB), "bob")
			setAwareness(t, browser, bobClient, cursorOf("bob", 1))
			testwait.Eventually(t, "the owner to hear the other process's browser", func() bool {
				return pair.taskA.awarenessRelay.hearsRemote(pair.artifactID)
			})
			return func() {
				browser.Close()
				testwait.Eventually(t, "the owner to stop hearing the browser that left", func() bool {
					return !pair.taskA.awarenessRelay.hearsRemote(pair.artifactID)
				})
			}
		}, false},
		{"first refused while the owner's queue was full", func(t *testing.T, pair processPair, owner *stalledOwner) func() {
			return owner.fillQueue(t, pair)
		}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			owner := &stalledOwner{entered: make(chan struct{}, 1), released: make(chan struct{})}
			pair := ownerQueryProcessesHearing(t, func(service *Service) roombus.Receiver {
				owner.Service = service
				return owner
			})
			before := queryStanding(t, pair)
			body, err := json.Marshal(roombus.Query{ID: "asked-again", Sender: pair.taskB.processID, Room: pair.artifactID, Kind: roombus.QueryHolds, Owner: before.Owner, Fence: before.Fence})
			if err != nil {
				t.Fatal(err)
			}
			leave := test.occupy(t, pair, owner)
			answer := sendOwnerQuestion(t, pair, body)
			if answer.Refused != test.refused {
				t.Fatalf("the first answer = %+v, want refused %t", answer, test.refused)
			}
			if !answer.Refused && !answer.Holds && !answer.HearsRemote {
				t.Fatalf("the first answer = %+v, want the document open", answer)
			}
			leave()
			if pair.taskA.roomHeld(pair.artifactID) || pair.taskA.awarenessRelay.hearsRemote(pair.artifactID) {
				t.Fatal("the document is still open at its owner, so the repeated question could release nothing anyway")
			}
			if answer := sendOwnerQuestion(t, pair, body); !answer.Holds {
				t.Fatalf("the repeated question's answer = %+v, want the document held", answer)
			}
			if after := queryStanding(t, pair); after != before || !pair.taskA.roomOwners.Owns(pair.artifactID) {
				t.Fatalf("the repeated question changed ownership from %+v to %+v", before, after)
			}
			answers, err := pair.taskB.askRoomOwner(testwait.Context(t), before, roombus.QueryHolds)
			if err != nil || len(answers) != 1 || answers[0].holds || answers[0].hearsRemote {
				t.Fatalf("a new question's answers = %+v, %v, want the empty room", answers, err)
			}
			if after := queryStanding(t, pair); after.Owner != "" || after.Fence != before.Fence || pair.taskA.roomOwners.Owns(pair.artifactID) {
				t.Fatalf("a new question at the same fence left ownership %+v, want fence %d released", after, before.Fence)
			}
		})
	}
}

func TestAHoldsQuestionPastTheRememberedBoundReleasesNothing(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{false, true} {
		name := "judged past the bound"
		if refused {
			name = "refused past the bound"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, room, fake := newFakeSettleService(t)
			takeQueryOwner(t, service, room)
			owned := processPair{database: service.store, artifactID: room, taskA: service}
			before := queryStanding(t, owned)
			question := func(id string, fence int64) roombus.Query {
				return roombus.Query{ID: id, Sender: "asker", Room: room, Kind: roombus.QueryHolds, Owner: service.processID, Fence: fence}
			}
			ask := func(id string, fence int64) roombus.Answer {
				t.Helper()
				answer, answered := service.Queried(testwait.Context(t), question(id, fence))
				if !answered {
					t.Fatalf("the owner left question %q unanswered", id)
				}
				return answer
			}
			requireKept := func(when string) {
				t.Helper()
				if answer := ask("past-the-bound", before.Fence); !answer.Holds {
					t.Fatalf("%s, the answer = %+v, want the document held", when, answer)
				}
				if after := queryStanding(t, owned); after != before || !service.roomOwners.Owns(room) {
					t.Fatalf("%s, the question changed ownership from %+v to %+v", when, before, after)
				}
			}
			for n := range roomQuestionLimit {
				if answer := ask(strconv.Itoa(n), before.Fence+1); answer.Holds {
					t.Fatalf("question %d of %d was judged past the bound: %+v", n+1, roomQuestionLimit, answer)
				}
			}

			fake.Advance(time.Minute)
			if refused {
				service.QueryRefused(question("past-the-bound", before.Fence))
			} else {
				requireKept("with every remembered question unexpired")
			}
			fake.Advance(time.Minute + time.Nanosecond)
			requireKept("repeated once the older questions expired")

			fake.Advance(time.Minute)
			if answer := ask("0", before.Fence); answer.Holds || answer.HearsRemote {
				t.Fatalf("an expired question's answer = %+v, want the empty room", answer)
			}
			if after := queryStanding(t, owned); after.Owner != "" || after.Fence != before.Fence || service.roomOwners.Owns(room) {
				t.Fatalf("an expired question left ownership %+v, want fence %d released", after, before.Fence)
			}
		})
	}
}

func TestARefusedQuestionThatCanReleaseNothingIsNotRemembered(t *testing.T) {
	t.Parallel()
	service, room, _ := newFakeSettleService(t)
	takeQueryOwner(t, service, room)
	owned := processPair{database: service.store, artifactID: room, taskA: service}
	before := queryStanding(t, owned)
	question := roombus.Query{ID: "one-question", Sender: "asker", Room: room, Kind: roombus.QueryHolds, Owner: service.processID, Fence: before.Fence}
	share, unfenced := question, question
	share.Kind, unfenced.Fence = roombus.QueryShare, 0
	service.QueryRefused(share)
	service.QueryRefused(unfenced)
	if after := queryStanding(t, owned); after != before || !service.roomOwners.Owns(room) {
		t.Fatalf("the refused questions changed ownership from %+v to %+v", before, after)
	}
	answer, answered := service.Queried(testwait.Context(t), question)
	if !answered || answer.Holds || answer.HearsRemote {
		t.Fatalf("the first question that can release = %+v, answered %t, want the empty room", answer, answered)
	}
	if after := queryStanding(t, owned); after.Owner != "" || after.Fence != before.Fence || service.roomOwners.Owns(room) {
		t.Fatalf("the first question that can release left ownership %+v, want fence %d released", after, before.Fence)
	}
}

func TestAJudgedRoomQuestionIsRememberedForTwoMinutes(t *testing.T) {
	t.Parallel()
	began := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	var history roomQuestionHistory
	for _, step := range []struct {
		after time.Duration
		id    string
		first bool
	}{
		{0, "one", true},
		{0, "one", false},
		{time.Minute, "two", true},
		{2 * time.Minute, "one", false},
		{2*time.Minute + time.Nanosecond, "one", true},
		{2*time.Minute + time.Nanosecond, "two", false},
	} {
		first, err := history.judge(step.id, began.Add(step.after))
		if err != nil || first != step.first {
			t.Fatalf("question %q after %v: first %t, %v; want first %t", step.id, step.after, first, err, step.first)
		}
	}
}
