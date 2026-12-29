package docs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newQueryProcesses(t *testing.T) processPair {
	t.Helper()
	return newQueryProcessesOnClock(t, nil)
}

func newQueryProcessesOnClock(t *testing.T, serviceClock clock.Clock) processPair {
	t.Helper()
	pair := newSeededProcessPairOnClock(t, lostEditDocument, nil, serviceClock)
	pair.runRoomSync(t)
	if err := pair.taskB.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task B's room: %v", err)
	}
	return pair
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

type roomAnswerParts struct {
	parts map[int]roomAnswerPart
	last  int
}

func (p *roomAnswerParts) assemble() (roomAnswer, error) {
	answer := roomAnswer{}
	var updates strings.Builder
	for number := 0; number <= p.last; number++ {
		part, ok := p.parts[number]
		if !ok {
			return roomAnswer{}, fmt.Errorf("part %d of %d is missing", number, p.last+1)
		}
		answer.process = part.Process
		answer.holds = answer.holds || part.Holds
		answer.tooLarge = answer.tooLarge || part.TooLarge
		answer.actors = append(answer.actors, part.Actors...)
		updates.WriteString(part.Updates)
	}
	if updates.Len() > 0 {
		decoded, err := base64.StdEncoding.DecodeString(updates.String())
		if err != nil {
			return roomAnswer{}, err
		}
		answer.updates = decoded
	}
	return answer, nil
}

func askLegacyRoom(t *testing.T, pair processPair, kind string) []roomAnswer {
	t.Helper()
	answers, err := queryLegacyRoom(testwait.Context(t), pair, kind)
	if err != nil {
		t.Fatal(err)
	}
	return answers
}

func queryLegacyRoom(ctx context.Context, pair processPair, kind string) ([]roomAnswer, error) {
	observer, err := pair.database.Pool.Dedicated(ctx, "legacy room query observer")
	if err != nil {
		return nil, fmt.Errorf("connect the legacy room query observer: %w", err)
	}
	defer observer.Close(context.Background())
	if _, err := observer.Exec(ctx, "listen "+documentAnswerChannel); err != nil {
		return nil, fmt.Errorf("listen for the legacy room answer: %w", err)
	}
	query := roomQuery{ID: uuid.NewString(), Sender: pair.taskA.processID, Room: pair.artifactID, Kind: kind}
	payload, err := json.Marshal(query)
	if err != nil {
		return nil, fmt.Errorf("encode the legacy room query: %w", err)
	}
	if _, err := pair.database.Pool.Exec(ctx, `select pg_notify($1, $2)`, documentQueryChannel, string(payload)); err != nil {
		return nil, fmt.Errorf("send the legacy room query: %w", err)
	}
	parts := &roomAnswerParts{parts: make(map[int]roomAnswerPart), last: -1}
	for {
		note, err := observer.WaitForNotification(ctx)
		if err != nil {
			return nil, fmt.Errorf("wait for the legacy room answer: %w", err)
		}
		var part roomAnswerPart
		if err := json.Unmarshal([]byte(note.Payload), &part); err != nil {
			return nil, fmt.Errorf("decode the legacy room answer: %w", err)
		}
		if part.ID != query.ID || part.Process != pair.taskB.processID {
			continue
		}
		parts.parts[part.Part] = part
		if part.Last {
			parts.last = part.Part
		}
		if parts.last >= 0 && len(parts.parts) == parts.last+1 {
			answer, err := parts.assemble()
			if err != nil {
				return nil, fmt.Errorf("assemble the legacy room answer: %w", err)
			}
			return []roomAnswer{answer}, nil
		}
	}
}

func TestAFlushWaitsForTheOtherProcessesHeldAppend(t *testing.T) {
	t.Parallel()
	pair := newQueryProcesses(t)
	pair.heldEditOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, replaceRun("Bravo paragraph.", "Bravo paragraph, by bob."))
	defer pair.gateB.release()
	ctx := testwait.Context(t)
	returned := make(chan readOrError[[]roomAnswer], 1)
	go func() {
		answers, err := queryLegacyRoom(ctx, pair, roomQueryFlush)
		returned <- readOrError[[]roomAnswer]{Read: answers, Err: err}
	}()
	testwait.UntilBeforeAnswer(t, "B to wait on its held append for an older build's flush", "legacy flush", returned, func() (int, bool) {
		waiters := appendWaiters(pair.taskB, pair.artifactID)
		return waiters, waiters > 0
	})
	pair.gateB.release()
	got := testwait.Receive(t, "the older build's flush answer", returned)
	if got.Err != nil {
		t.Fatal(got.Err)
	}
	answers := got.Read
	if len(answers) != 1 || !answers[0].holds || len(answers[0].actors) != 0 {
		t.Fatalf("legacy flush answers = %+v", answers)
	}
	if text := storedMarkdown(t, pair.database, pair.artifactID); !strings.Contains(text, "by bob") {
		t.Fatalf("legacy flush answered before bob's edit was stored: %q", text)
	}
}

func TestAShareReturnsTheOtherProcessesInFlightAppend(t *testing.T) {
	t.Parallel()
	pair := newQueryProcesses(t)
	bob := model.Actor{Kind: "user", ID: "bob"}
	paragraph := "Bob's long paragraph " + strings.Repeat("with many words ", 1200) + "ends."
	pair.heldEditOnB(t, 1, bob, appendBlocks(t, paragraph+"\n"))
	defer pair.gateB.release()
	answers := askLegacyRoom(t, pair, roomQueryShare)
	if len(answers) != 1 || !answers[0].holds || answers[0].tooLarge || len(answers[0].updates) <= roomSyncPayloadLimit || !reflect.DeepEqual(answers[0].actors, []model.Actor{bob}) {
		t.Fatalf("legacy share answers = %+v", answers)
	}
	if text := storedMarkdown(t, pair.database, pair.artifactID); strings.Contains(text, "Bob's long paragraph") {
		t.Fatal("the legacy share stored the held append")
	}
	if text := storedDocumentWith(t, pair.database, pair.artifactID, answers[0].updates); !strings.Contains(text, paragraph) {
		t.Fatalf("legacy share lost bob's paragraph: %q", text)
	}
	pair.gateB.release()
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	if count := strings.Count(storedMarkdown(t, pair.database, pair.artifactID), "Bob's long paragraph"); count != 1 {
		t.Fatalf("stored bob's paragraph %d times, want once", count)
	}
}

func deliverRoomQuery(t *testing.T, service *Service, sender, room, kind string) {
	t.Helper()
	payload, err := json.Marshal(roomQuery{ID: uuid.NewString(), Sender: sender, Room: room, Kind: kind})
	if err != nil {
		t.Fatal(err)
	}
	service.roomQueries.query(context.Background(), string(payload))
}

// If this test fails because it is brittle, delete it.
func TestARoomQueryOfAnotherProcessEndsAPendingBatchesLinger(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	pair := newQueryProcessesOnClock(t, fake)
	pair.taskB.roomQueries.wait = roomQueryWait
	pair.heldEditOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, replaceRun("Bravo paragraph.", "Bravo paragraph, by bob."))
	defer pair.gateB.release()
	state := pair.taskB.lockExistingState(pair.artifactID)
	if len(state.updateClasses) == 0 {
		pair.taskB.unlockState(pair.artifactID, state)
		t.Fatal("task B queued no class for bob's edit")
	}
	class := state.updateClasses[len(state.updateClasses)-1]
	lingering := state.appendLinger.wait()
	pair.taskB.unlockState(pair.artifactID, state)
	asked := time.Now()
	due := fake.Now().Add(roomQueryWait)
	deliverRoomQuery(t, pair.taskB, pair.taskA.processID, pair.artifactID, roomQueryFlush)
	testwait.Receive(t, "the legacy flush to wake B's lingering batch", lingering)
	state = pair.taskB.lockExistingState(pair.artifactID)
	flushed, waiters := state.appendsFlushed, state.appendWaiters
	pair.taskB.unlockState(pair.artifactID, state)
	if flushed.Before(asked) {
		t.Fatalf("task B recorded its appends flushed at %v, before the query at %v", flushed, asked)
	}
	if waiters == 0 {
		t.Fatal("task B counts no append waiter while its flush waits on persistence")
	}
	if _, wake, wait := pair.taskB.roomBatchThrough(pair.artifactID, class, true); wake != nil {
		t.Fatalf("the batch still lingers %v", wait)
	}
	requireDueAt(t, fake, "the legacy flush's wait for B's held append", due)
	if waiters := appendWaiters(pair.taskB, pair.artifactID); waiters == 0 {
		t.Fatal("the legacy flush stopped waiting before its deadline")
	}
	fake.Advance(time.Nanosecond)
	testwait.Until(t, "the legacy flush's append waiter to leave at its deadline", func() (int, bool) {
		waiters := appendWaiters(pair.taskB, pair.artifactID)
		return waiters, waiters == 0
	})
	if waiting := pair.gateB.waiting.Load(); waiting != 1 {
		t.Fatalf("task B has %d appends held at the flush deadline, want one", waiting)
	}
	if text := storedMarkdown(t, pair.database, pair.artifactID); strings.Contains(text, "by bob") {
		t.Fatalf("the flush deadline stored bob's held append: %q", text)
	}
}

func TestAShareHoldsEveryQueuedUpdateOfAPendingBatch(t *testing.T) {
	t.Parallel()
	pair := newQueryProcesses(t)
	pair.heldEditOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, "Bob's first paragraph.\n"))
	defer pair.gateB.release()
	editAsPeer(t, pair.taskB, pair.artifactID, appendBlocks(t, "Bob's second paragraph.\n"))
	answers := askLegacyRoom(t, pair, roomQueryShare)
	shared := storedDocumentWith(t, pair.database, pair.artifactID, answers[0].updates)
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
	pair := newQueryProcesses(t)
	pair.heldEditOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, strings.Repeat("Bob's huge paragraph. ", 4000)+"\n"))
	defer pair.gateB.release()
	answers := askLegacyRoom(t, pair, roomQueryShare)
	if len(answers) != 1 || !answers[0].holds || !answers[0].tooLarge || len(answers[0].updates) != 0 {
		t.Fatalf("legacy share answers = %+v, want too large without updates", answers)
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

func TestARoomAnswerTooLargeForOneNotificationIsSplitIntoParts(t *testing.T) {
	t.Parallel()
	actors := make([]model.Actor, 0, 300)
	for index := range 300 {
		actors = append(actors, model.Actor{Kind: "user", ID: fmt.Sprintf("reader-with-a-long-login-%03d", index)})
	}
	updates := []byte(strings.Repeat("an update's bytes ", 2000))
	payloads, err := roomAnswerPayloads(nil, roomAnswerPart{ID: "query", Process: "member", Holds: true}, actors, base64.StdEncoding.EncodeToString(updates))
	if err != nil || len(payloads) < 3 {
		t.Fatalf("split answer: %d parts, %v", len(payloads), err)
	}
	parts := &roomAnswerParts{parts: make(map[int]roomAnswerPart), last: -1}
	for _, payload := range slices.Backward(payloads) {
		if len(payload) > roomSyncPayloadLimit {
			t.Fatalf("legacy answer exceeds the payload bound: %d", len(payload))
		}
		var part roomAnswerPart
		if err := json.Unmarshal([]byte(payload), &part); err != nil {
			t.Fatal(err)
		}
		parts.parts[part.Part] = part
		if part.Last {
			parts.last = part.Part
		}
	}
	answer, err := parts.assemble()
	if err != nil || !answer.holds || answer.process != "member" || !reflect.DeepEqual(answer.actors, actors) || string(answer.updates) != string(updates) {
		t.Fatalf("legacy answer did not round trip: %+v, %v", answer, err)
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
