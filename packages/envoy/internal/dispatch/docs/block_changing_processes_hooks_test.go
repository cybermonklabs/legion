//go:build testhooks

package docs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newPageOnTheOtherProcess(t *testing.T, markdown string, editOnOwner bool) (processPair, *roomPeer) {
	t.Helper()
	pair := newBusProcessPair(t, func(pair processPair) { seedServiceText(t, pair.taskA, pair.artifactID, markdown) })
	pair.taskA.srv.RoomIdleTimeout, pair.taskB.srv.RoomIdleTimeout = heldRoomIdleTimeout, heldRoomIdleTimeout
	page := newRoomPeer(t, pair.taskB, pair.artifactID, 7, model.Actor{Kind: "user", ID: "bob"}, nil)
	owner := pair.taskB
	if editOnOwner {
		owner = pair.taskA
	}
	takeQueryOwner(t, owner, pair.artifactID)
	pair.pageShowsOnA(t)
	closeDocumentRoom(t, pair.taskA, pair.artifactID)
	return pair, page
}

func (pair processPair) pageShowsOnA(t *testing.T) {
	t.Helper()
	entries, err := decodeAwarenessEntries(awarenessStates(4242, 1, uint64(time.Now().UnixMilli()), `{"user":{"name":"bob"}}`))
	if err != nil {
		t.Fatal(err)
	}
	pair.taskB.roomBus.PublishAwareness(pair.artifactID, []byte(numberedAwareness(t, pair.taskB.processID, pair.artifactID, uint64(time.Now().UnixMicro()), false, entries[0].raw)))
	testwait.Eventually(t, "process A to hear process B's page", func() bool { return pair.pageIsKnownOnA() })
}

func (pair processPair) pageIsKnownOnA() bool {
	return slices.Contains(pair.taskA.awarenessRelay.processesWithPages(pair.artifactID), pair.taskB.processID)
}

func (pair processPair) editOnA(t *testing.T, versioned func(), ops ...model.EditOp) error {
	t.Helper()
	if !pair.pageIsKnownOnA() {
		t.Fatal("process A does not know of process B's page, so the edit asks nobody")
	}
	rig := &openPageRig{t: t, service: pair.taskA, id: pair.artifactID}
	return rig.edit(context.Background(), versioned, ops)
}

func TestAnEditAsksTheOtherProcessForItsPagesLetters(t *testing.T) {
	t.Parallel()
	for _, place := range []struct {
		name  string
		owner bool
		open  bool
	}{
		{"the edit runs on the owner", true, true}, {"the edit runs on the owner, where the document is closed", true, false},
		{"the page is on the owner", false, true}, {"the page is on the owner, and the document is closed where the edit runs", false, false},
	} {
		for _, row := range []struct {
			name      string
			page      pageChange
			versioned bool
			words     string
			list      bool
			unknown   bool
			ops       []model.EditOp
		}{
			{name: "a letter before the first question", page: pageTypesBefore("The red", "walks", "x"), words: foxWords},
			{name: "a letter between the two questions", page: pageTypesBefore("The red", "walks", "x"), versioned: true, words: foxWords},
			{name: "a letter in another paragraph", page: pageTypesBefore("Closing", "line", "x"), versioned: true},
			{name: "more letters in another paragraph than an answer holds", page: pageSwaps("Closing", "line", strings.Repeat("many words ", roomShareLimit/10)), versioned: true, unknown: true},
			{name: "the paragraph deleted", page: pageRemovesBlock("The red"), versioned: true, words: foxWords},
			{name: "a letter in a paragraph that the edit deletes", page: pageTypesBefore("The red", "walks", "x"), versioned: true, words: foxWords, ops: []model.EditOp{{Op: "delete", Find: foxBlock}}},
			{name: "both add a paragraph", page: pageAddsParagraph(1, "The person's paragraph."), versioned: true, list: true, ops: []model.EditOp{{Op: "insert", After: "Opening line.", Markdown: "The agent's paragraph."}}},
		} {
			t.Run(place.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				pair, page := newPageOnTheOtherProcess(t, foxText, place.owner)
				if place.open {
					if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
						t.Fatal(err)
					}
				}
				pair.gateB.hold()
				types := func() {
					row.page(page)
					waitFor(t, roomWait(t), "process B's store of the page's change to wait", func() bool { return pair.gateB.waiting.Load() > 0 })
				}
				var versioned func()
				if row.versioned {
					versioned = types
				} else {
					pair.taskA.afterForkRead = onFirst(pair.artifactID, types)
				}
				ops := row.ops
				if ops == nil {
					ops = []model.EditOp{replaced("fox", "wolf")}
				}
				err := pair.editOnA(t, versioned, ops...)
				pair.taskA.afterForkRead = nil
				refused := row.words != "" || row.list || row.unknown
				if refused {
					requireBlockChanging(t, err, ErrBlockChanging{Words: row.words, List: row.list, Again: true})
					var met *ErrBlockChanging
					errors.As(err, &met)
					pair.taskA.awaitingBlockChange = func(string) { t.Error("the next run waits for a change that this process does not hear of") }
					AwaitChange(WithChangeAwaited(context.Background(), met))
				} else if err != nil {
					t.Fatalf("the edit beside a change of another block: %v", err)
				}
				pair.gateB.release()
				waitForLandedAppends(t, pair.taskB, pair.artifactID)
				if stored := storedMarkdown(t, pair.database, pair.artifactID); strings.Contains(stored, "wolf") == refused && row.ops == nil {
					t.Errorf("the stored document reads\n%s", stored)
				}
			})
		}
	}
}

type silentProcess struct {
	roombus.Transport
	asked atomic.Int64
}

func (s *silentProcess) Request(ctx context.Context, subject string, _ []byte, _ envoybus.QueueBound, _ func(envoybus.RoomMessage) bool) (envoybus.Replies, error) {
	if strings.HasSuffix(subject, "."+string(roombus.KindOwner)) {
		s.asked.Add(1)
	}
	<-ctx.Done()
	return envoybus.Replies{}, ctx.Err()
}

func TestAProcessThatDoesNotAnswerHoldsAnEditOnce(t *testing.T) {
	t.Parallel()
	rig := newOpenPageRig(t, foxText)
	silent := &silentProcess{Transport: roombus.None()}
	rig.service.roomBus = roombus.New(silent, rig.service.processID, roombus.Options{})
	rig.service.roomAnswerWait = func() time.Duration { return 20 * time.Millisecond }
	rig.service.lastAnswerWait = rig.service.roomAnswerWait
	if _, err := rig.service.store.Pool.Exec(testwait.Context(t), `
		insert into doc_room_state (artifact_id, owner, owner_fence) values ($1, gen_random_uuid(), 1)
		on conflict (artifact_id) do update set owner = excluded.owner, owner_fence = doc_room_state.owner_fence + 1
	`, rig.id); err != nil {
		t.Fatal(err)
	}
	err := rig.edit(context.Background(), func() { pageTypesBefore("The red", "walks", "x")(rig.page) }, []model.EditOp{replaced("fox", "wolf")})
	var met *ErrBlockChanging
	if !errors.As(err, &met) {
		t.Fatalf("the edit beside a letter ended with %v, want the refusal of a block that somebody changed", err)
	}
	if asked := silent.asked.Load(); asked != 1 {
		t.Errorf("the edit asked the silent process %d times, want once", asked)
	}
	if err := rig.edit(WithChangeAwaited(context.Background(), met), nil, []model.EditOp{replaced("fox", "wolf")}); err != nil {
		t.Fatalf("the edit made again beside a process that does not answer: %v", err)
	}
	if asked := silent.asked.Load(); asked != 1 {
		t.Errorf("the edit and its next run asked the silent process %d times, want once", asked)
	}
	rig.requireText(strings.NewReplacer("fox", "wolf", "walks", "xwalks").Replace(foxText))
}

func TestAnEditAsksNobodyWhereNoOtherProcessHasTheDocument(t *testing.T) {
	t.Parallel()
	rig := newOpenPageRig(t, foxText)
	silent := &silentProcess{Transport: roombus.None()}
	rig.service.roomBus = roombus.New(silent, rig.service.processID, roombus.Options{})
	takeQueryOwner(t, rig.service, rig.id)
	if err := rig.edit(context.Background(), nil, []model.EditOp{replaced("fox", "wolf")}); err != nil {
		t.Fatal(err)
	}
	if asked := silent.asked.Load(); asked != 0 {
		t.Errorf("an edit of a document that only this process has open asked others %d times, want never", asked)
	}
}

func TestAnEditReadsNoClosedDocumentAgainWhereNobodyHasChanges(t *testing.T) {
	t.Parallel()
	pair, _ := newPageOnTheOtherProcess(t, foxText, true)
	published, readAgain := false, false
	pair.taskA.beforePublish = func(write *liveWrite) { published, readAgain = true, write.asRead != nil }
	err := pair.editOnA(t, nil, replaced("fox", "wolf"))
	pair.taskA.beforePublish = nil
	if err != nil {
		t.Fatalf("the edit beside a page of the other process that changes nothing: %v", err)
	}
	if !published || readAgain {
		t.Errorf("published = %t, and the stored document was read again = %t, want true and false", published, readAgain)
	}
}
