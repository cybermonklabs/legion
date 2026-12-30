package docs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newQueryProcesses(t *testing.T) processPair {
	t.Helper()
	return newQueryProcessesTo(t, nil, nil)
}

func newQueryProcessesTo(t *testing.T, logger *slog.Logger, serviceClock clock.Clock) processPair {
	t.Helper()
	return newQueryProcessesOf(t, lostEditDocument, logger, serviceClock)
}

func newQueryProcessesOf(t *testing.T, markdown string, logger *slog.Logger, serviceClock clock.Clock) processPair {
	t.Helper()
	pair := newSeededProcessPairOnClock(t, markdown, logger, serviceClock)
	pair.runRoomSync(t)
	if err := pair.taskB.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task B's room: %v", err)
	}
	return pair
}

func paragraphHolding(t *testing.T, fragment *crdt.YXmlFragment, text string) (*crdt.YXmlElement, *crdt.YXmlText) {
	t.Helper()
	for _, child := range fragment.Children() {
		block, isElement := child.(*crdt.YXmlElement)
		if !isElement {
			continue
		}
		for _, inner := range block.Children() {
			if held, isText := inner.(*crdt.YXmlText); isText && held.ToString() == text {
				return block, held
			}
		}
	}
	t.Fatalf("the document has no paragraph %.40q", text)
	return nil, nil
}

func theSameID(id string) string { return id }

type roomChange func(t *testing.T, fragment *crdt.YXmlFragment) func(txn *crdt.Transaction)

func withoutEverySecondCharacter(text string) roomChange {
	return func(t *testing.T, fragment *crdt.YXmlFragment) func(txn *crdt.Transaction) {
		_, held := paragraphHolding(t, fragment, text)
		deletions := slices.Repeat([]crdt.Delta{{Op: crdt.DeltaOpDelete, Delete: 1}, {Op: crdt.DeltaOpRetain, Retain: 1}}, len(text)/2)
		return func(txn *crdt.Transaction) { held.ApplyDelta(txn, deletions) }
	}
}

func settingTheBlockID(text string, next func(id string) string) roomChange {
	return func(t *testing.T, fragment *crdt.YXmlFragment) func(txn *crdt.Transaction) {
		block, _ := paragraphHolding(t, fragment, text)
		id, held := block.GetAttribute(pmdoc.BlockIDAttr)
		if !held {
			t.Fatalf("the paragraph %q has no block id to set", text)
		}
		return func(txn *crdt.Transaction) { block.SetAttribute(txn, pmdoc.BlockIDAttr, next(id)) }
	}
}

func changeAsPeer(t *testing.T, room *crdt.Doc, change roomChange) (update []byte) {
	t.Helper()
	peer := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(peer, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
		t.Fatalf("sync a peer from the room: %v", err)
	}
	synced := peer.StateVector()
	peer.Transact(change(t, peer.GetXmlFragment(fragmentName)))
	return crdt.EncodeStateAsUpdateV1(peer, synced)
}

func (pair processPair) heldChangeOnB(t *testing.T, connection uint64, actor model.Actor, change roomChange) {
	t.Helper()
	pair.gateB.hold()
	pair.taskB.addConnection(pair.artifactID, connection, actor)
	room := pair.taskB.srv.GetDoc(pair.artifactID)
	if room == nil {
		t.Fatal("task B's room is not resident")
	}
	if err := crdt.ApplyUpdateV1(room, changeAsPeer(t, room, change), "peer"); err != nil {
		t.Fatalf("apply the peer's change to task B's room: %v", err)
	}
	waitFor(t, roomWait(t), "task B's append of the change to wait at the gate", func() bool { return pair.gateB.waiting.Load() == 1 })
}

func storedDocumentWith(t *testing.T, database *store.Store, artifactID string, updates ...[]byte) string {
	t.Helper()
	loaded, err := NewPgVersioned(database).Load(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("load the stored document: %v", err)
	}
	doc := newDocumentCopy()
	for _, update := range append([][]byte{loaded.Update}, updates...) {
		if len(update) == 0 {
			continue
		}
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			t.Fatalf("apply an update to the stored document: %v", err)
		}
	}
	tree, err := treeOf(doc)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}
	markdown, err := renderTree(tree)
	if err != nil {
		t.Fatalf("render the document: %v", err)
	}
	return markdown
}

func TestAFlushWaitsForTheOtherProcessesHeldAppend(t *testing.T) {
	t.Parallel()
	pair := newQueryProcesses(t)
	bob := model.Actor{Kind: "user", ID: "bob"}
	pair.heldEditOnB(t, 1, bob, replaceRun("Bravo paragraph.", "Bravo paragraph, by bob."))
	if stored := storedMarkdown(t, pair.database, pair.artifactID); strings.Contains(stored, "by bob") {
		t.Fatalf("the store holds bob's edit %q while its append is held, so nothing here is tested", stored)
	}

	type flushed struct {
		answers []roomAnswer
		asked   bool
		err     error
	}
	returned := make(chan flushed, 1)
	go func() {
		answers, asked, err := pair.taskA.roomQueries.ask(context.Background(), pair.database.Pool, pair.artifactID, roomQueryFlush)
		returned <- flushed{answers, asked, err}
	}()
	testwait.UntilBeforeAnswer(t, "task B's room to wait on its held append for the flush", "task A's flush", returned, func() (int, bool) {
		waiters := appendWaiters(pair.taskB, pair.artifactID)
		return waiters, waiters > 0
	})
	pair.gateB.release()
	got := testwait.Receive(t, "task A's flush to return once task B's held append was let go", returned)
	if got.err != nil || !got.asked {
		t.Fatalf("task A's flush = asked %t, %v; want task B asked", got.asked, got.err)
	}
	answers := got.answers
	if len(answers) != 1 || answers[0].process != pair.taskB.ProcessID() || !answers[0].holds {
		t.Fatalf("task A's flush answers = %+v, want task B's one, holding the room", answers)
	}
	if len(answers[0].actors) != 0 {
		t.Fatalf("task B's flush answer names actors %+v, which no asker of a flush reads", answers[0].actors)
	}
	if stored := storedMarkdown(t, pair.database, pair.artifactID); !strings.Contains(stored, "by bob") {
		t.Fatalf("the store reads %q once task B answered the flush, without bob's edit", stored)
	}
}

func TestARoomQueryGoesOnWhenItsSendDoesNotGetOut(t *testing.T) {
	t.Parallel()
	pair := newQueryProcesses(t)
	sender := pair.taskA.roomSyncSender
	sender.turn <- struct{}{}
	defer func() { <-sender.turn }()
	type asked struct {
		answers []roomAnswer
		others  bool
		err     error
	}
	returned := make(chan asked, 1)
	go func() {
		answers, others, err := pair.taskA.roomQueries.ask(context.Background(), pair.database.Pool, pair.artifactID, roomQueryFlush)
		returned <- asked{answers, others, err}
	}()
	got := testwait.Receive(t, "the query to go on without the answers it could not ask for", returned)
	if got.err != nil || !got.others || len(got.answers) != 0 {
		t.Fatalf("a query whose send never got its turn = %+v, want it to go on with no answer and to know of the other process", got)
	}
}

func TestAShareReturnsTheOtherProcessesInFlightAppend(t *testing.T) {
	t.Parallel()
	stored := strings.Repeat("ab", 6000)
	pair := newQueryProcessesOf(t, lostEditDocument+"\n"+stored+"\n", nil, clocktest.New(time.Now()))
	bob := model.Actor{Kind: "user", ID: "bob"}
	typed := "Bob's long paragraph " + strings.Repeat("with many words ", 6000) + "ends."
	pair.heldChangeOnB(t, 1, bob, withoutEverySecondCharacter(stored))
	editAsPeer(t, pair.taskB, pair.artifactID, appendBlocks(t, typed+"\n"))

	answers, asked, err := pair.taskA.roomQueries.ask(testwait.Context(t), pair.database.Pool, pair.artifactID, roomQueryShare)
	if err != nil || !asked {
		t.Fatalf("task A's share = asked %t, %v; want task B asked", asked, err)
	}
	if len(answers) != 1 || !answers[0].holds {
		t.Fatalf("task A's share has %d answers, want task B's one, holding the room", len(answers))
	}
	if answers[0].tooLarge {
		t.Fatalf("task B answered that its updates are too large to share, with %d typed characters among them; want its deletions, which fit", len(typed))
	}
	if len(answers[0].updates) <= roomSyncPayloadLimit {
		t.Fatalf("task B shared %d bytes, which fit one notification; the test wants an answer in parts", len(answers[0].updates))
	}
	if !reflect.DeepEqual(answers[0].actors, []model.Actor{bob}) {
		t.Fatalf("task B answered actors %+v, want bob", answers[0].actors)
	}
	if before := storedMarkdown(t, pair.database, pair.artifactID); !strings.Contains(before, stored) {
		t.Fatal("the store holds bob's deletions while their append is held: the share appended them")
	}
	shared := storedDocumentWith(t, pair.database, pair.artifactID, answers[0].updates)
	if !strings.Contains(shared, strings.Repeat("b", len(stored)/2)) {
		t.Fatalf("the stored document with task B's shared updates still holds what bob deleted: %.200q", shared)
	}
	if strings.Contains(shared, "Bob's long paragraph") {
		t.Fatal("the stored document with task B's shared updates holds the paragraph that bob typed; want his deletions alone")
	}
	pair.gateB.release()
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	if after := storedMarkdown(t, pair.database, pair.artifactID); strings.Count(after, "Bob's long paragraph") != 1 {
		t.Fatalf("once the gate opened the store holds bob's paragraph %d times; want it stored once, by task B's own append", strings.Count(after, "Bob's long paragraph"))
	}
}

func deliverRoomQuery(t *testing.T, service *Service, sender, room, kind string) {
	t.Helper()
	payload, err := json.Marshal(roomQuery{ID: uuid.NewString(), Sender: sender, Room: room, Kind: kind})
	if err != nil {
		t.Fatalf("encode the %s query: %v", kind, err)
	}
	service.roomQueries.query(context.Background(), string(payload))
}

// If this test fails because it is brittle, delete it.
func TestARoomQueryOfAnotherProcessEndsAPendingBatchesLinger(t *testing.T) {
	t.Parallel()
	pair := newQueryProcesses(t)
	pair.taskB.roomQueries.waitEach = func() time.Duration {
		if end, bounded := testwait.GiveUpAt(t); bounded {
			return time.Until(end)
		}
		return 1<<63 - 1
	}
	pair.heldEditOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, replaceRun("Bravo paragraph.", "Bravo paragraph, by bob."))
	defer pair.gateB.release()
	state := pair.taskB.lockExistingState(pair.artifactID)
	if len(state.updateClasses) == 0 {
		pair.taskB.unlockState(pair.artifactID, state)
		t.Fatal("task B's room queued no class for bob's edit, so no batch of it can linger")
	}
	class := state.updateClasses[len(state.updateClasses)-1]
	lingering := state.appendLinger.wait()
	pair.taskB.unlockState(pair.artifactID, state)
	asked := time.Now()

	deliverRoomQuery(t, pair.taskB, pair.taskA.ProcessID(), pair.artifactID, roomQueryFlush)

	testwait.Receive(t, "the query to wake one of task B's lingering appends, which otherwise hold the answer up for a linger", lingering)
	state = pair.taskB.lockExistingState(pair.artifactID)
	flushed, waiters := state.appendsFlushed, state.appendWaiters
	pair.taskB.unlockState(pair.artifactID, state)
	if flushed.Before(asked) {
		t.Fatalf("task B recorded its appends asked for at %v, before the query at %v: an update recorded in between lingers all the same", flushed, asked)
	}
	if waiters == 0 {
		t.Fatal("task B counts no waiter on its appends while it answers the flush, so a keystroke its room takes meanwhile lingers while the answer waits")
	}
	if _, wake, wait := pair.taskB.roomBatchThrough(pair.artifactID, class, true); wake != nil {
		t.Fatalf("the batch of an update task B's room recorded before the query lingers another %v", wait)
	}
}

func TestAShareHoldsEveryQueuedUpdateOfAPendingBatch(t *testing.T) {
	t.Parallel()
	pair := newQueryProcesses(t)
	bob := model.Actor{Kind: "user", ID: "bob"}
	replacing := func(paragraph, typed string) func(*pmdoc.Node) *pmdoc.Node {
		return func(tree *pmdoc.Node) *pmdoc.Node {
			return appendBlocks(t, typed+"\n")(withoutTopLevelBlock(paragraph)(tree))
		}
	}
	pair.heldEditOnB(t, 1, bob, replacing("Alpha paragraph.", "Bob's first paragraph."))
	editAsPeer(t, pair.taskB, pair.artifactID, replacing("Bravo paragraph.", "Bob's second paragraph."))

	started := time.Now()
	answers, asked, err := pair.taskA.roomQueries.ask(context.Background(), pair.database.Pool, pair.artifactID, roomQueryShare)
	if err != nil || !asked {
		t.Fatalf("task A's share = asked %t, %v; want task B asked", asked, err)
	}
	if len(answers) != 1 || !answers[0].holds || answers[0].tooLarge {
		t.Fatalf("task A's share answers = %+v after %v, want task B's one, holding the room", answers, time.Since(started))
	}
	shared := storedDocumentWith(t, pair.database, pair.artifactID, answers[0].updates)
	for _, paragraph := range []string{"Alpha paragraph.", "Bravo paragraph."} {
		if strings.Contains(shared, paragraph) {
			t.Fatalf("the stored document with task B's shared updates reads %q, with %q, which bob deleted: an update of its pending batch is listed nowhere", shared, paragraph)
		}
	}

	pair.gateB.release()
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	instance := pair.taskB.instanceOf(pair.taskB.srv.GetDoc(pair.artifactID))
	if instance == nil {
		t.Fatal("task B holds no room instance of the document once its batch was stored")
	}
	if listed := instance.unstoredUpdates(); len(listed) != 0 {
		t.Fatalf("task B's room lists %d of its stored updates as unstored, want none: each leaves the list with its own call", len(listed))
	}
	stored := storedMarkdown(t, pair.database, pair.artifactID)
	for _, paragraph := range []string{"Bob's first paragraph.", "Bob's second paragraph."} {
		if count := strings.Count(stored, paragraph); count != 1 {
			t.Fatalf("the store reads %q, holding %q %d times, want once", stored, paragraph, count)
		}
	}
}

func TestAShareTooLargeForOneQueryAnswersTooLarge(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelWarn)
	stored := strings.Repeat("ab", 20000)
	pair := newQueryProcessesOf(t, stored+"\n", logger, nil)
	pair.heldChangeOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, withoutEverySecondCharacter(stored))
	mark := logs.Len()

	answers, _, err := pair.taskA.roomQueries.ask(context.Background(), pair.database.Pool, pair.artifactID, roomQueryShare)
	if err != nil {
		t.Fatalf("task A's share: %v", err)
	}
	if len(answers) != 1 || !answers[0].holds || !answers[0].tooLarge || len(answers[0].updates) != 0 {
		t.Fatalf("task A's share answers = %+v, want task B's one, holding the room, too large and with no updates", answers)
	}
	if warned := linesHolding(logs.String()[mark:], "more not-yet-stored updates than one query shares"); !strings.Contains(warned, pair.taskB.ProcessID()) {
		t.Fatalf("task A logged no WARN naming task B for its too-large share; logged:\n%s", logs.String()[mark:])
	}
}

func TestAMemberThatNeverAnswersCostsTheWaitAndAWarn(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelWarn)
	fake := clocktest.New(time.Now())
	pair := newQueryProcessesTo(t, logger, fake)
	pair.taskA.roomQueries.wait = roomQueryWait
	silent := uuid.NewString()
	conn, err := pair.database.Pool.Dedicated(context.Background(), ListenerApplicationPrefix+silent)
	if err != nil {
		t.Fatalf("connect the silent member: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	mark := logs.Len()
	answered := func() (string, bool) {
		queries := pair.taskA.roomQueries
		queries.mu.Lock()
		defer queries.mu.Unlock()
		if len(queries.pending) != 1 {
			return fmt.Sprintf("%d queries pending", len(queries.pending)), false
		}
		var answeredBy, waitingOn []string
		for _, pending := range queries.pending {
			for _, answer := range pending.answers {
				answeredBy = append(answeredBy, answer.process)
			}
			for member := range pending.waiting {
				waitingOn = append(waitingOn, member)
			}
		}
		return fmt.Sprintf("answered by %v, waiting on %v", answeredBy, waitingOn),
			slices.Equal(answeredBy, []string{pair.taskB.ProcessID()}) && slices.Equal(waitingOn, []string{silent})
	}
	type asked struct {
		answers []roomAnswer
		asked   bool
		err     error
	}
	for _, kind := range []string{roomQueryHolds, roomQueryFlush, roomQueryShare} {
		returned := make(chan asked, 1)
		go func() {
			answers, members, err := pair.taskA.roomQueries.ask(context.Background(), pair.database.Pool, pair.artifactID, kind)
			returned <- asked{answers, members, err}
		}()
		fake.AwaitArmedAt(t, kind+"'s wait for the members' answers", fake.Now().Add(roomQueryWait))
		testwait.UntilBeforeAnswer(t, "task B's answer filed under task A's "+kind+" query, which waits on the silent member alone", kind, returned, answered)
		fake.Advance(roomQueryWait)
		got := testwait.Receive(t, kind+" to return once its wait ran out", returned)
		if got.err != nil || !got.asked {
			t.Fatalf("%s: asked %t, %v; want the members asked", kind, got.asked, got.err)
		}
		if len(got.answers) != 1 || got.answers[0].process != pair.taskB.ProcessID() {
			t.Fatalf("%s answers = %+v, want task B's alone", kind, got.answers)
		}
	}
	warned := linesHolding(logs.String()[mark:], "did not answer a document room query")
	if strings.Count(warned, silent) != 3 {
		t.Fatalf("task A logged %q; want a WARN naming the silent member for each of its three queries", warned)
	}
	waited := "waited=" + roomQueryWait.String()
	for line := range strings.Lines(warned) {
		if !strings.Contains(line, waited) {
			t.Fatalf("task A logged %q; want %s, the wait the fake moved through, on each WARN", line, waited)
		}
	}
}

func TestAFlushIsNeverSentUnderTheDocumentsAdvisoryLock(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelWarn)
	pair := newQueryProcessesTo(t, logger, nil)
	mark := logs.Len()
	ctx := context.Background()
	tx, err := pair.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if read, err := readRoomQueryMembers(ctx, tx, pair.artifactID, true); err != nil || read.locked {
		t.Fatalf("before the lock, the members' read says locked %t, %v; want unlocked", read.locked, err)
	}
	if err := lockDocumentRoom(ctx, tx, pair.artifactID); err != nil {
		t.Fatalf("take the document's advisory lock: %v", err)
	}
	if read, err := readRoomQueryMembers(ctx, tx, pair.artifactID, true); err != nil || !read.locked {
		t.Fatalf("under the lock, the members' read says locked %t, %v; want locked", read.locked, err)
	}
	if read, err := readRoomQueryMembers(ctx, tx, uuid.NewString(), true); err != nil || read.locked {
		t.Fatalf("another document's lock read says locked %t, %v; want unlocked", read.locked, err)
	}

	pair.taskA.roomQueries.waitEach = func() time.Duration {
		t.Error("a flush under the document's lock was sent and waited for the members' answers")
		return 0
	}
	answers, _, err := pair.taskA.roomQueries.ask(ctx, tx, pair.artifactID, roomQueryFlush)
	if err != nil || len(answers) != 0 {
		t.Fatalf("a flush under the lock = %+v, %v; want it skipped", answers, err)
	}
	if logged := linesHolding(logs.String()[mark:], "level=ERROR"); !strings.Contains(logged, "flush was asked for while holding") {
		t.Fatalf("a flush under the lock logged no ERROR; logged:\n%s", logs.String()[mark:])
	}
}

func TestALostWriteNamesTheParticipantsOfEveryProcess(t *testing.T) {
	t.Parallel()
	pair := newQueryProcesses(t)
	alice := model.Actor{Kind: "user", ID: "alice"}
	bob := model.Actor{Kind: "user", ID: "bob"}
	if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task A's room: %v", err)
	}
	pair.taskA.addConnection(pair.artifactID, 1, alice)
	pair.taskB.addConnection(pair.artifactID, 2, bob)
	pair.taskB.addConnection(pair.artifactID, 3, lostEditAgent)

	edit := startEditInFlight(t, pair.taskA, pair.artifactID, model.EditOp{
		Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph edited.",
	})
	pair.heldEditOnB(t, 4, bob, withoutTopLevelBlock("Alpha paragraph."))

	_, err := pair.taskA.NamedVersion(edit.ctx, pair.artifactID, "the agent's version", lostEditAgent)
	var lost *ErrEditLost
	if !errors.As(err, &lost) {
		t.Fatalf("the agent's version after bob deleted its paragraph on task B = %v, want the write refused as lost", err)
	}
	if !reflect.DeepEqual(lost.Ops, []int{0}) {
		t.Fatalf("lost operations = %v, want [0]", lost.Ops)
	}
	if want := []model.Actor{alice, bob}; !reflect.DeepEqual(lost.Participants, want) {
		t.Fatalf("participants = %+v, want %+v: the connected actors of both processes, once each, without the writer", lost.Participants, want)
	}

	edit.ledger.Discard()
	if err := edit.tx.Rollback(context.Background()); err != nil {
		t.Fatalf("roll back the refused write: %v", err)
	}
	pair.gateB.release()
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	if stored := storedMarkdown(t, pair.database, pair.artifactID); strings.Contains(stored, "Alpha") {
		t.Fatalf("the store reads %q once the refused write rolled back and task B's gate opened; want bob's delete stored", stored)
	}
}

func TestALiveWriteForksOnlyOnceTheOtherProcessHasStoredItsRoom(t *testing.T) {
	t.Parallel()
	pair := newQueryProcesses(t)
	pair.heldEditOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, withoutTopLevelBlock("Alpha paragraph."))
	released := time.AfterFunc(150*time.Millisecond, pair.gateB.release)
	defer released.Stop()
	_, err := joinedApplyOps(pair.taskA, pair.artifactID, []model.EditOp{{Op: "replace", Find: "Alpha paragraph.", With: "Alpha edited."}}, lostEditAgent, nil)
	var gone *ErrQuoteNotFound
	if !errors.As(err, &gone) {
		t.Fatalf("the agent's edit through task A of the paragraph bob deleted on task B = %v, want ErrQuoteNotFound: the write forked a store without the delete", err)
	}
	if pair.taskA.roomHeld(pair.artifactID) {
		t.Fatal("the refused write left a room of the document on task A")
	}
}

func TestAPublishedWritesLossIsJudgedAtTheStoredHeadAfterTheOtherProcessFlushes(t *testing.T) {
	t.Parallel()
	pair := newQueryProcesses(t)
	bob := model.Actor{Kind: "user", ID: "bob"}
	var once sync.Once
	pair.taskA.afterLiveCommit = func(string) {
		once.Do(func() {
			pair.heldEditOnB(t, 1, bob, withoutFirstTopLevelBlock)
			time.AfterFunc(150*time.Millisecond, pair.gateB.release)
		})
	}
	lost, verdict := committedEdit(t, pair.taskA, pair.artifactID, model.EditOp{Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph, extended."})
	if !verdict || !reflect.DeepEqual(lost, []int{0}) {
		t.Fatalf("the published write's lost operations = %v (verdict %t), want [0]: bob's delete on task B removed its text", lost, verdict)
	}
	if pair.taskA.roomHeld(pair.artifactID) {
		t.Fatal("the cold write's publish loaded a room on task A")
	}
}

func committedEdit(t *testing.T, service *Service, artifactID string, op model.EditOp) (lost []int, verdict bool) {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the edit: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{op}, lostEditAgent, nil); err != nil {
		t.Fatalf("the agent's edit: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the agent's edit: %v", err)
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
		t.Fatalf("load task B's room: %v", err)
	}
	waitForLandedAppends(t, taskB, artifactID)
	if taskA.roomHeld(artifactID) {
		t.Fatal("task A holds a room, so the write would not be cold")
	}

	edit := startEditInFlight(t, taskA, artifactID, model.EditOp{Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph, by the agent."})
	taskB.addConnection(artifactID, 1, model.Actor{Kind: "user", ID: "bob"})
	if err := browserStyleWrite(taskB, artifactID, replaceRun("Bravo paragraph.", "Bravo paragraph, by bob."), make(chan struct{})); err != nil {
		t.Fatalf("bob's edit on task B: %v", err)
	}
	waitFor(t, roomWait(t), "bob's append to queue on the document's advisory lock", func() bool {
		return waitingAdvisoryLocks(t, database) > 0
	})
	if stored := storedMarkdown(t, database, artifactID); strings.Contains(stored, "by bob") {
		t.Fatalf("bob's edit was stored while the write held the document's lock: %q", stored)
	}

	if _, err := taskA.NamedVersion(edit.ctx, artifactID, "both", lostEditAgent); err != nil {
		t.Fatalf("the agent's version: %v", err)
	}
	if err := edit.ledger.Commit(context.Background()); err != nil {
		t.Fatalf("commit the agent's write: %v", err)
	}
	markdown, _ := latestVersionOf(t, database, artifactID)
	if !strings.Contains(markdown, "by the agent") || strings.Contains(markdown, "by bob") {
		t.Fatalf("the cold write's version reads %q; want the agent's edit alone, bob's append being queued behind its lock", markdown)
	}
	waitForLandedAppends(t, taskB, artifactID)
	waitFor(t, roomWait(t), "bob's edit to be stored once the write let go of the lock", func() bool {
		return strings.Contains(storedMarkdown(t, database, artifactID), "by bob")
	})
	if stored := storedMarkdown(t, database, artifactID); !strings.Contains(stored, "by the agent") {
		t.Fatalf("the stored document reads %q; want the agent's edit and bob's", stored)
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
	if err != nil {
		t.Fatalf("split the answer: %v", err)
	}
	if len(payloads) < 3 {
		t.Fatalf("the answer went in %d notifications, want several", len(payloads))
	}
	parts := &roomAnswerParts{parts: make(map[int]roomAnswerPart), last: -1}
	for _, payload := range slices.Backward(payloads) {
		if len(payload) > roomSyncPayloadLimit {
			t.Fatalf("a part of %d bytes passes the %d-byte limit", len(payload), roomSyncPayloadLimit)
		}
		var part roomAnswerPart
		if err := json.Unmarshal([]byte(payload), &part); err != nil {
			t.Fatalf("decode a part: %v", err)
		}
		parts.parts[part.Part] = part
		if part.Last {
			parts.last = part.Part
		}
	}
	if parts.last != len(payloads)-1 {
		t.Fatalf("the last part is numbered %d, want %d", parts.last, len(payloads)-1)
	}
	answer, err := parts.assemble()
	if err != nil {
		t.Fatalf("assemble the answer: %v", err)
	}
	if !answer.holds || answer.process != "member" || !reflect.DeepEqual(answer.actors, actors) || string(answer.updates) != string(updates) {
		t.Fatalf("the assembled answer differs from the one split: holds %t, process %q, %d actors, %d bytes of updates",
			answer.holds, answer.process, len(answer.actors), len(answer.updates))
	}
}

var notifiedChannel = regexp.MustCompile(`pg_notify\s*\(\s*(?:'([^']+)'|\$(\d+))?`)

func channelsTheDatabaseNotifies(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(testwait.Context(t), `
		select pg_get_functiondef(oid) from pg_proc
		where pronamespace = 'public'::regnamespace and prokind in ('f', 'p')`)
	if err != nil {
		t.Fatalf("read the database's functions: %v", err)
	}
	definitions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the database's functions: %v", err)
	}
	var channels []string
	for _, definition := range definitions {
		for _, named := range notifiedChannel.FindAllStringSubmatch(definition, -1) {
			if named[1] == "" {
				t.Fatalf("a function of the database notifies a channel that its text does not name, so no test can listen on it:\n%s", definition)
			}
			channels = append(channels, named[1])
		}
	}
	return channels
}

func channelsTheRoomsHear(service *Service) []string {
	var channels []string
	for _, handler := range newRoomSync(service).handlers() {
		for _, channel := range handler.channels {
			channels = append(channels, channel.name)
		}
	}
	return channels
}

func channelsNotifiedBy(t *testing.T, recorder *roundTripRecorder) []string {
	t.Helper()
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	var channels []string
	for _, trip := range recorder.trips {
		if trip.prepare {
			continue
		}
		for _, sql := range trip.sql {
			for _, named := range notifiedChannel.FindAllStringSubmatch(sql, -1) {
				channel := named[1]
				if at, err := strconv.Atoi(named[2]); err == nil && !trip.batch && at <= len(trip.args) {
					channel, _ = trip.args[at-1].(string)
				}
				if channel == "" {
					t.Fatalf("a process notified a channel that this test cannot read off its statement:\n%s", sql)
				}
				channels = append(channels, channel)
			}
		}
	}
	return channels
}

func listenWithNoRights(t *testing.T, database *store.Store, channels []string) (heard func() []*pgconn.Notification) {
	t.Helper()
	ctx := testwait.Context(t)
	role := "listener_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	password := uuid.NewString()
	if _, err := database.Pool.Exec(ctx, "create role "+role+" login password '"+password+"'"); err != nil {
		t.Fatalf("create the listening login (this test needs a role that may create roles): %v", err)
	}
	testcleanup.Add(t, func() {
		if _, err := database.Pool.Exec(context.Background(), "drop role "+role); err != nil {
			t.Errorf("drop the listening login: %v", err)
		}
	})
	login := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.User, config.ConnConfig.Password = role, password
		config.MinConns, config.MinIdleConns = 0, 0
	})
	conn, err := login.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("connect the listening login: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	for _, channel := range append(slices.Clone(channels), documentTestMarkerChannel) {
		if _, err := conn.Exec(ctx, "listen "+pgx.Identifier{channel}.Sanitize()); err != nil {
			t.Fatalf("listen on %s: %v", channel, err)
		}
	}
	return func() []*pgconn.Notification {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `select pg_notify($1, '')`, documentTestMarkerChannel); err != nil {
			t.Fatalf("send the marker behind every other notification: %v", err)
		}
		var notifications []*pgconn.Notification
		for {
			notification, err := conn.WaitForNotification(ctx)
			if err != nil {
				t.Fatalf("hear the notifications up to the marker: %v", err)
			}
			if notification.Channel == documentTestMarkerChannel {
				return notifications
			}
			notifications = append(notifications, notification)
		}
	}
}

var base64Run = regexp.MustCompile(`[A-Za-z0-9+/]{4,}`)

func readableIn(payload string) string {
	readable := payload
	for _, run := range base64Run.FindAllString(payload, -1) {
		if decoded, err := base64.StdEncoding.DecodeString(run[:len(run)-len(run)%4]); err == nil {
			readable += "\n" + string(decoded)
		}
	}
	return readable
}

func TestALoginThatListensHearsNoTypedTextAndNoSessionTitle(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'DOC'`); err != nil {
		t.Fatalf("make the document's project private: %v", err)
	}
	statements := new(roundTripRecorder)
	taskA, serverA := newTestServiceInstance(t, storetest.TracedStore(t, database, statements))
	taskB, gateB := newGatedServiceInstanceOnClock(t, storetest.TracedStore(t, database, statements), nil, nil)
	taskA.roomQueries.wait, taskB.roomQueries.wait = roomWait(t), roomWait(t)
	pair := processPair{
		database: database, artifactID: artifactID,
		taskA: taskA, serverA: serverA,
		taskB: taskB, serverB: newTestServer(t, taskB), gateB: gateB,
	}
	channels := append(channelsTheRoomsHear(taskA), channelsTheDatabaseNotifies(t, database)...)
	heard := listenWithNoRights(t, database, channels)
	seedServiceText(t, taskA, artifactID, lostEditDocument)
	pair.runRoomSync(t)

	const title = "Moonlit ledger of Wexcombe"
	session := tokenSession()
	session.Origin = &model.ActorOrigin{Host: "devbox", SessionTitle: title}
	connectWithScope(t, handedCallerServer(t, taskB, SocketCaller{Actor: session}).URL, artifactID, session.ID, "readonly", lostEditDocument)
	page := connectWithScope(t, pair.serverB.URL, artifactID, "carol", "read-write", lostEditDocument)
	if err := page.SetAwareness(uint64(page.Doc.ClientID()), map[string]any{"user": map[string]any{"name": "carol"}}); err != nil {
		t.Fatalf("share carol's cursor: %v", err)
	}
	edit := startEditInFlight(t, taskA, artifactID, model.EditOp{
		Op: "replace", Find: "Bravo paragraph.", With: "Bravo paragraph of Hollowbrook.",
	})
	gateB.hold()
	typeOver(t, page, "Alpha paragraph.", "Alpha Quillfeather marmalade.")
	waitFor(t, roomWait(t), "task B's append of carol's typing to wait at the gate", func() bool { return gateB.waiting.Load() == 1 })
	asked, err := pmdoc.Parse(":::ask{#thistledown-gooseberry urgency=\"med\" multiple=\"false\"}\nWhich juniper goes first?\n:::\n")
	if err != nil {
		t.Fatalf("parse the question: %v", err)
	}
	editAsPeer(t, taskB, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(tree.Children, asked.Children...)
		return tree
	})
	if _, err := taskA.NamedVersion(edit.ctx, artifactID, "the agent's version", lostEditAgent); err != nil {
		t.Fatalf("the agent's version beside carol's typing: %v", err)
	}
	gateB.release()
	if err := edit.ledger.Commit(context.Background()); err != nil {
		t.Fatalf("commit the agent's write: %v", err)
	}
	settleCurrentGeneration(t, taskB, artifactID)
	if stored := storedMarkdown(t, database, artifactID); !strings.Contains(stored, "Quillfeather marmalade") || !strings.Contains(stored, "Hollowbrook") || !strings.Contains(stored, "thistledown-gooseberry") {
		t.Fatalf("the store reads %q, want carol's text and question and the agent's text in it", stored)
	}

	notifications := heard()
	shared := false
	for _, notification := range notifications {
		readable := readableIn(notification.Payload)
		for _, text := range []string{"Quillfeather", "marmalade", "Hollowbrook", "Alpha", "juniper", "thistledown", "gooseberry", title, "Moonlit", "Wexcombe"} {
			if strings.Contains(readable, text) {
				t.Errorf("a login with no right in the database hears %q on %s: %.700q", text, notification.Channel, readable)
			}
		}
		var part roomAnswerPart
		if notification.Channel == documentAnswerChannel && json.Unmarshal([]byte(notification.Payload), &part) == nil && part.Updates != "" {
			shared = true
			if want := []model.Actor{{Kind: "session", ID: session.ID}, {Kind: "user", ID: "carol"}}; !reflect.DeepEqual(part.Actors, want) {
				t.Errorf("task B's share names the actors %+v, want %+v: the kind and the id of each, and nothing else", part.Actors, want)
			}
		}
	}
	if !shared {
		t.Fatalf("the login heard %d notifications and no share of task B among them, so nothing here is tested", len(notifications))
	}
	sent := channelsNotifiedBy(t, statements)
	if !slices.Contains(sent, documentAnswerChannel) {
		t.Fatalf("the statements of both processes notify %q, without the share, so they show no channel that the login misses", sent)
	}
	for _, channel := range sent {
		if !slices.Contains(channels, channel) {
			t.Errorf("a process notified %s, which the login does not listen on: register the channel with the room sync, or add it here", channel)
		}
	}
}

func TestTheDeletionsOfAnUpdateHoldNoStruct(t *testing.T) {
	t.Parallel()
	const seed = "Alpha paragraph."
	stored := crdt.New(crdt.WithClientID(1))
	text := stored.GetText("text")
	stored.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, seed, nil) })
	state := crdt.EncodeStateAsUpdateV1(stored, nil)
	typing := func(client crdt.ClientID, changes ...func(*crdt.Transaction, *crdt.YText)) (updates [][]byte) {
		doc := crdt.New(crdt.WithClientID(client))
		if err := crdt.ApplyUpdateV1(doc, state, nil); err != nil {
			t.Fatalf("read the stored text: %v", err)
		}
		typed := doc.GetText("text")
		for _, change := range changes {
			before := doc.StateVector()
			doc.Transact(func(txn *crdt.Transaction) { change(txn, typed) })
			updates = append(updates, crdt.EncodeStateAsUpdateV1(doc, before))
		}
		return updates
	}
	insert := func(at int, words string) func(*crdt.Transaction, *crdt.YText) {
		return func(txn *crdt.Transaction, text *crdt.YText) { text.Insert(txn, at, words, nil) }
	}
	remove := func(at, length int) func(*crdt.Transaction, *crdt.YText) {
		return func(txn *crdt.Transaction, text *crdt.YText) { text.Delete(txn, at, length) }
	}
	bob := typing(2, insert(0, "one "), insert(0, "two "), insert(0, "three "), remove(14, 5))
	carol := typing(3, insert(0, "four "), remove(5, 6))
	for _, row := range []struct {
		name    string
		updates [][]byte
		want    string
	}{
		{"typing alone", bob[:1], seed},
		{"typing and a deletion", bob, " paragraph."},
		{"a gap behind the first struct", [][]byte{bob[0], bob[2], bob[3]}, " paragraph."},
		{"a gap before the first struct", [][]byte{bob[2], bob[3]}, " paragraph."},
		{"two writers", append(slices.Clone(bob), carol...), "paragraph."},
		{"a deletion alone", carol[1:], "paragraph."},
	} {
		t.Run(row.name, func(t *testing.T) {
			whole, err := mergeUpdates(row.updates)
			if err != nil {
				t.Fatalf("merge the updates: %v", err)
			}
			deletions, err := deletionsOf(whole)
			if err != nil {
				t.Fatalf("cut the update to its deletions: %v", err)
			}
			from, to, err := crdt.ParseUpdateMeta(deletions)
			if err != nil {
				t.Fatalf("read the cut update: %v", err)
			}
			if len(to) != 0 {
				t.Errorf("the cut update still holds structs of %d writers, from %v to %v, want none", len(to), from, to)
			}
			reader := crdt.New(crdt.WithClientID(9))
			for _, update := range [][]byte{state, deletions} {
				if err := crdt.ApplyUpdateV1(reader, update, nil); err != nil {
					t.Fatalf("apply an update: %v", err)
				}
			}
			if got := reader.GetText("text").ToString(); got != row.want {
				t.Errorf("the stored text reads %q after the cut update, want %q", got, row.want)
			}
		})
	}
}

func TestAWriteInABlockThatAnotherProcessMovesIsRefusedAndLandsWhenRepeated(t *testing.T) {
	t.Parallel()
	bob := model.Actor{Kind: "user", ID: "bob"}
	for _, row := range []struct {
		name   string
		move   func(t *testing.T, pair processPair)
		stored string
	}{
		{"moved", func(t *testing.T, pair processPair) {
			pair.heldEditOnB(t, 1, bob, movingTopLevelBlockLast("Alpha paragraph."))
		}, "Bravo paragraph.\n\nAlpha paragraph edited.\n"},
		{"moved and moved back", func(t *testing.T, pair processPair) {
			pair.heldEditOnB(t, 1, bob, movingTopLevelBlockLast("Alpha paragraph."))
			editAsPeer(t, pair.taskB, pair.artifactID, movingTopLevelBlockLast("Bravo paragraph."))
		}, "Alpha paragraph edited.\n\nBravo paragraph.\n"},
		{"its id set again to the same value", func(t *testing.T, pair processPair) {
			pair.heldChangeOnB(t, 1, bob, settingTheBlockID("Alpha paragraph.", theSameID))
		}, "Alpha paragraph edited.\n\nBravo paragraph.\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pair := newQueryProcesses(t)
			write := model.EditOp{Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph edited."}
			edit := startEditInFlight(t, pair.taskA, pair.artifactID, write)
			row.move(t, pair)

			_, err := pair.taskA.NamedVersion(edit.ctx, pair.artifactID, "the agent's version", lostEditAgent)
			var lost *ErrEditLost
			if err == nil {
				pair.gateB.release()
				if err := edit.ledger.Commit(context.Background()); err != nil {
					t.Fatalf("commit the agent's write: %v", err)
				}
				waitForLandedAppends(t, pair.taskB, pair.artifactID)
				t.Fatalf("the agent's write was kept, and the store reads %q; want it refused as lost, since an answer of deletions does not say which block holds its text now",
					storedMarkdown(t, pair.database, pair.artifactID))
			}
			if !errors.As(err, &lost) || !reflect.DeepEqual(lost.Ops, []int{0}) {
				t.Fatalf("the agent's version = %v, want its operation 0 refused as lost", err)
			}
			edit.ledger.Discard()
			if err := edit.tx.Rollback(context.Background()); err != nil {
				t.Fatalf("roll back the refused write: %v", err)
			}
			pair.gateB.release()
			waitForLandedAppends(t, pair.taskB, pair.artifactID)
			if stored := storedMarkdown(t, pair.database, pair.artifactID); strings.Contains(stored, "edited") {
				t.Fatalf("the store reads %q after the refusal, want nothing of the agent's write in it", stored)
			}

			if _, err := joinedApplyOps(pair.taskA, pair.artifactID, []model.EditOp{write}, lostEditAgent, nil); err != nil {
				t.Fatalf("the agent's write, sent again: %v", err)
			}
			if stored := storedMarkdown(t, pair.database, pair.artifactID); stored != row.stored {
				t.Fatalf("the store reads %q after the repeated write, want %q", stored, row.stored)
			}
		})
	}
}

func TestTheDeletionsOfAnUpdateGiveItsVerdict(t *testing.T) {
	t.Parallel()
	seed := crdt.New(crdt.WithClientID(1))
	tree, err := pmdoc.Parse(lostEditDocument)
	if err != nil {
		t.Fatalf("parse the document: %v", err)
	}
	pmdoc.EnsureBlockIDs(tree)
	fragment := seed.GetXmlFragment(fragmentName)
	seed.Transact(func(txn *crdt.Transaction) { err = pmdoc.Update(txn, fragment, tree) })
	if err != nil {
		t.Fatalf("seed the document: %v", err)
	}
	agent, _ := peerEdit(t, seed, replaceRun("Alpha paragraph.", "Alpha paragraph, by the agent."))
	inserted, err := pmdoc.AuthoredTextRuns(agent.GetXmlFragment(fragmentName), agent.ClientID(), 0, nil)
	if err != nil || len(inserted) != 1 {
		t.Fatalf("the agent's text stands in %d blocks, %v; want one", len(inserted), err)
	}
	written := make(map[string]struct{}, len(inserted))
	for block := range inserted {
		written[block] = struct{}{}
	}
	check := newLossCheck(agent.ClientID(), 0, []map[string]struct{}{written}, inserted)
	edited := func(edit func(*pmdoc.Node) *pmdoc.Node) []byte {
		_, update := peerEdit(t, seed, edit)
		return update
	}
	merged := func(updates ...[]byte) []byte {
		update, err := mergeUpdates(updates)
		if err != nil {
			t.Fatalf("merge the updates: %v", err)
		}
		return update
	}
	typist, typed := peerEdit(t, seed, appendBlocks(t, "Charlie paragraph.\n"))
	_, typedAway := peerEdit(t, typist, withoutTopLevelBlock("Charlie paragraph."))
	mover, moved := peerEdit(t, seed, movingTopLevelBlockLast("Alpha paragraph."))
	_, movedBack := peerEdit(t, mover, movingTopLevelBlockLast("Bravo paragraph."))
	deleted := edited(withoutTopLevelBlock("Alpha paragraph."))
	idSetAgain := changeAsPeer(t, seed, settingTheBlockID("Alpha paragraph.", theSameID))
	idChanged := changeAsPeer(t, seed, settingTheBlockID("Alpha paragraph.", func(id string) string { return id + "-other" }))
	for _, row := range []struct {
		name                  string
		update                []byte
		byUpdate, byDeletions []int
	}{
		{"the block is deleted", deleted, []int{0}, []int{0}},
		{"the block is moved", moved, []int{0}, []int{0}},
		{"the block gets another id", idChanged, []int{0}, []int{0}},
		{"the block's id is set again and the block deleted", merged(idSetAgain, deleted), []int{0}, []int{0}},
		{"the text around the agent's is typed over", edited(replaceRun("Alpha paragraph.", "Omega.")), nil, nil},
		{"another block is deleted", edited(withoutTopLevelBlock("Bravo paragraph.")), nil, nil},
		{"a block is added", typed, nil, nil},
		{"a block is added and deleted before it is stored", merged(typed, typedAway), nil, nil},
		{"the block is moved and moved back", merged(moved, movedBack), nil, []int{0}},
		{"the block's id is set again", idSetAgain, nil, []int{0}},
	} {
		t.Run(row.name, func(t *testing.T) {
			deletions, err := deletionsOf(row.update)
			if err != nil {
				t.Fatalf("cut the update to its deletions: %v", err)
			}
			for _, answer := range []struct {
				form    string
				updates []byte
				lost    []int
			}{{"the whole update, as the release before sends it", row.update, row.byUpdate}, {"its deletions", deletions, row.byDeletions}} {
				lost, err := lostWithSharedUpdates(nil, "room", check, agent, []roomAnswer{{holds: true, updates: answer.updates}})
				if err != nil {
					t.Fatalf("judge %s: %v", answer.form, err)
				}
				if !slices.Equal(lost, answer.lost) {
					t.Errorf("with %s the lost operations are %v, want %v", answer.form, lost, answer.lost)
				}
			}
		})
	}
}

func TestAParticipantOnAnotherProcessIsNamedByKindAndID(t *testing.T) {
	t.Parallel()
	pair := newQueryProcesses(t)
	if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task A's room: %v", err)
	}
	carol := PersonCaller("carol").Actor
	session := tokenSession()
	session.Origin = &model.ActorOrigin{SessionTitle: "Moonlit ledger of Wexcombe"}
	pair.taskA.addConnection(pair.artifactID, 1, carol)
	pair.taskB.addConnection(pair.artifactID, 2, carol)
	pair.taskB.addConnection(pair.artifactID, 3, session)

	answers, _, err := pair.taskA.roomQueries.ask(testwait.Context(t), pair.database.Pool, pair.artifactID, roomQueryShare)
	if err != nil {
		t.Fatalf("task A's share: %v", err)
	}
	want := []model.Actor{{Kind: "session", ID: session.ID}, carol}
	if got := pair.taskA.lostWriteParticipants(pair.artifactID, nil, answers); !reflect.DeepEqual(got, want) {
		t.Fatalf("participants = %+v, want %+v: the session on task B by its kind and id, and carol as task A itself holds her", got, want)
	}
}
