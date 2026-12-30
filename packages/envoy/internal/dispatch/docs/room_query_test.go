package docs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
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
	pair := newSeededProcessPairOnClock(t, lostEditDocument, logger, serviceClock)
	pair.runRoomSync(t)
	if err := pair.taskB.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task B's room: %v", err)
	}
	return pair
}

func askOthers(ctx context.Context, service *Service, q store.Queryer, room, kind string) (answers []roomAnswer, others bool, err error) {
	asked, err := service.roomQueries.askMembers(ctx, q, room, kind)
	return asked.answers, len(asked.others) > 0, err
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
		answers, asked, err := askOthers(context.Background(), pair.taskA, pair.database.Pool, pair.artifactID, roomQueryFlush)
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
		answers, others, err := askOthers(context.Background(), pair.taskA, pair.database.Pool, pair.artifactID, roomQueryFlush)
		returned <- asked{answers, others, err}
	}()
	got := testwait.Receive(t, "the query to go on without the answers it could not ask for", returned)
	if got.err != nil || !got.others || len(got.answers) != 0 {
		t.Fatalf("a query whose send never got its turn = %+v, want it to go on with no answer and to know of the other process", got)
	}
}

func TestAShareReturnsTheOtherProcessesInFlightAppend(t *testing.T) {
	t.Parallel()
	pair := newQueryProcessesTo(t, nil, clocktest.New(time.Now()))
	bob := model.Actor{Kind: "user", ID: "bob"}
	paragraph := "Bob's long paragraph " + strings.Repeat("with many words ", 1200) + "ends."
	pair.heldEditOnB(t, 1, bob, appendBlocks(t, paragraph+"\n"))

	answers, asked, err := askOthers(testwait.Context(t), pair.taskA, pair.database.Pool, pair.artifactID, roomQueryShare)
	if err != nil || !asked {
		t.Fatalf("task A's share = asked %t, %v; want task B asked", asked, err)
	}
	if len(answers) != 1 || !answers[0].holds || answers[0].tooLarge {
		t.Fatalf("task A's share answers = %+v, want task B's one, holding the room", answers)
	}
	if len(answers[0].updates) <= roomSyncPayloadLimit {
		t.Fatalf("task B shared %d bytes, which fit one notification; the test wants an answer in parts", len(answers[0].updates))
	}
	if !reflect.DeepEqual(answers[0].actors, []model.Actor{bob}) {
		t.Fatalf("task B answered actors %+v, want bob", answers[0].actors)
	}
	if stored := storedMarkdown(t, pair.database, pair.artifactID); strings.Contains(stored, "Bob's long paragraph") {
		t.Fatalf("the store holds bob's paragraph while its append is held: the share appended it")
	}
	if shared := storedDocumentWith(t, pair.database, pair.artifactID, answers[0].updates); !strings.Contains(shared, paragraph) {
		t.Fatalf("the stored document with task B's shared updates reads %q, without bob's paragraph", shared)
	}
	pair.gateB.release()
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	if stored := storedMarkdown(t, pair.database, pair.artifactID); strings.Count(stored, "Bob's long paragraph") != 1 {
		t.Fatalf("once the gate opened the store reads %q; want bob's paragraph stored once, by task B's own append", stored)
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
	pair.heldEditOnB(t, 1, bob, appendBlocks(t, "Bob's first paragraph.\n"))
	editAsPeer(t, pair.taskB, pair.artifactID, appendBlocks(t, "Bob's second paragraph.\n"))

	started := time.Now()
	answers, asked, err := askOthers(context.Background(), pair.taskA, pair.database.Pool, pair.artifactID, roomQueryShare)
	if err != nil || !asked {
		t.Fatalf("task A's share = asked %t, %v; want task B asked", asked, err)
	}
	if len(answers) != 1 || !answers[0].holds || answers[0].tooLarge {
		t.Fatalf("task A's share answers = %+v after %v, want task B's one, holding the room", answers, time.Since(started))
	}
	shared := storedDocumentWith(t, pair.database, pair.artifactID, answers[0].updates)
	for _, paragraph := range []string{"Bob's first paragraph.", "Bob's second paragraph."} {
		if !strings.Contains(shared, paragraph) {
			t.Fatalf("the stored document with task B's shared updates reads %q, without %q: an update of its pending batch is listed nowhere", shared, paragraph)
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
	pair := newQueryProcessesTo(t, logger, nil)
	pair.heldEditOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, strings.Repeat("Bob's huge paragraph. ", 4000)+"\n"))
	mark := logs.Len()

	answers, _, err := askOthers(context.Background(), pair.taskA, pair.database.Pool, pair.artifactID, roomQueryShare)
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
			answers, members, err := askOthers(context.Background(), pair.taskA, pair.database.Pool, pair.artifactID, kind)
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
	answers, _, err := askOthers(ctx, pair.taskA, tx, pair.artifactID, roomQueryFlush)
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

func TestALossStaysUnknownWhenAProcessCannotBeAskedAfterTheCommit(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		cut  func(t *testing.T, pair processPair, stopB func()) (undo func())
	}{
		{"the question does not get out", func(_ *testing.T, pair processPair, _ func()) func() {
			pair.taskA.roomSyncSender.turn <- struct{}{}
			return func() { <-pair.taskA.roomSyncSender.turn }
		}},
		{"the process that answered the edit is listed no more, beside a silent one", func(t *testing.T, pair processPair, stopB func()) func() {
			stopB()
			testwait.Until(t, "task B to leave the members once its listener stopped", func() ([]string, bool) {
				members, err := roomSyncMembers(context.Background(), pair.database.Pool)
				if err != nil {
					t.Fatalf("read the members: %v", err)
				}
				return members, !slices.Contains(members, pair.taskB.ProcessID())
			})
			silent, err := pair.database.Pool.Dedicated(context.Background(), ListenerApplicationPrefix+uuid.NewString())
			if err != nil {
				t.Fatalf("connect a member that never answers: %v", err)
			}
			testcleanup.Add(t, func() { _ = silent.Close(context.Background()) })
			pair.taskA.roomQueries.waitEach = func() time.Duration { return time.Millisecond }
			return func() {}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			pair := newSeededProcessPair(t, lostEditDocument)
			runRoomSync(t, newRoomSync(pair.taskA))
			stopB := runRoomSync(t, newRoomSync(pair.taskB))
			if err := pair.taskB.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
				t.Fatalf("load task B's room: %v", err)
			}
			edit := startEditInFlight(t, pair.taskA, pair.artifactID, model.EditOp{Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph, extended."})
			if err := edit.ledger.Commit(context.Background()); err != nil {
				t.Fatalf("commit the agent's edit: %v", err)
			}
			if lost, known := edit.ledger.LostOps(pair.artifactID); !known || len(lost) != 0 {
				t.Fatalf("with every process answering, the verdict = %v (known %t), want nothing lost", lost, known)
			}
			judged := func() (lost []int, known bool) {
				write := edit.ledger.liveWriteFor(pair.artifactID)
				write.lost, write.lostVerdict = nil, false
				pair.taskA.recordPublishedLoss(write, nil)
				return edit.ledger.LostOps(pair.artifactID)
			}
			pair.heldEditOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, withoutFirstTopLevelBlock)

			undo := test.cut(t, pair, stopB)
			if lost, known := judged(); known {
				t.Errorf("while task B holds bob's delete and cannot be asked for it, the verdict = %v, want none", lost)
			}

			pair.gateB.release()
			waitForLandedAppends(t, pair.taskB, pair.artifactID)
			if lost, known := judged(); !known || !reflect.DeepEqual(lost, []int{0}) {
				t.Errorf("with bob's delete stored and task B not asked, the verdict = %v (known %t), want [0]", lost, known)
			}
			undo()
			if lost, known := judged(); !known || !reflect.DeepEqual(lost, []int{0}) {
				t.Errorf("with bob's delete stored and the question free to go out, the verdict = %v (known %t), want [0]", lost, known)
			}
		})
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
