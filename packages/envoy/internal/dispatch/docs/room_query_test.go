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
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Room queries (room_query.go) are how one process asks every other one about a document room: a
// flush waits for the other process's room to store what it applied, and a share hands over what
// it holds and has not stored, with who is connected there. The tests here run two
// services on one database, each on a pool of its own and each with its room sync running, as two
// envoy-dispatch processes do. Task B's room appends pass a gate the test holds (gatedAppends), so
// an update its room applied stays unstored for as long as a test needs.
//
// Every test over the pair runs both processes on a fake clock (newQueryProcessesOn): a query's
// wait for its answers, a flush's wait for its room's appends, an answer's send bound and the
// awareness relay's send bound (roomSyncSendTimeout, relayClock), which a test whose processes take
// a reader (heldEditOnB, addConnection) crosses, all run on the service's clock (Deps.Clock).
// Nothing moves the fake but the test that holds a query to its wait, which takes no reader and
// moves it to the wait's end itself, so none of them runs out, and a test waits for the answer
// itself, through the shared wait. Each process's listener hub runs on a held clock of its own that
// nothing moves (runRoomSyncOnClock, clocktest.Held), so the hub's idle wait, ping bound, LISTEN
// bound and backoff never fire, and a move of the pair's fake moves none of them.

// newQueryProcessesOn is the two-process pair (processPair, process_pair_test.go) the room
// queries are asked over: the lost-edit document, both processes' room sync running on listener
// hubs on a held clock (runRoomSyncOnClock, clocktest.Held), and task B's room resident, while
// task A holds none. Both processes run on pairClock and write their lines to logger
// (newSeededProcessPairOnClock).
func newQueryProcessesOn(t *testing.T, logger *slog.Logger, pairClock *clocktest.Fake) processPair {
	t.Helper()
	pair := newSeededProcessPairOnClock(t, lostEditDocument, logger, pairClock)
	pair.runRoomSyncOnClock(t, clocktest.Held())
	if err := pair.taskB.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task B's room: %v", err)
	}
	return pair
}

// storedDocumentWith is the stored document's rendering with updates applied over it.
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

// roomQueryResult is what one roomQueries.ask returned.
type roomQueryResult struct {
	answers []roomAnswer
	asked   bool
	err     error
}

// askOnTheSide runs service's kind query about room, its members read through q, on a goroutine
// of its own, so the test can read what the query waits on and move the clock while it waits; the
// channel hands back what it returned.
func askOnTheSide(ctx context.Context, service *Service, q Queryer, room, kind string) <-chan roomQueryResult {
	result := make(chan roomQueryResult, 1)
	go func() {
		answers, asked, err := service.roomQueries.ask(ctx, q, room, kind)
		result <- roomQueryResult{answers: answers, asked: asked, err: err}
	}()
	return result
}

// queriesAwaiting is how many room queries of its own service waits on answers to, and the members
// they wait on, sorted.
func queriesAwaiting(service *Service) (queries int, members []string) {
	service.roomQueries.mu.Lock()
	defer service.roomQueries.mu.Unlock()
	for _, pending := range service.roomQueries.pending {
		for member := range pending.waiting {
			members = append(members, member)
		}
	}
	slices.Sort(members)
	return len(service.roomQueries.pending), members
}

// appendWaitersOn is how many waiters service's room of room counts on its appends
// (roomState.appendWaiters): each flush it is answering, from the moment the query reached it
// until its answer has gone (askRoomAppends), and each wait for the room's own appends
// (waitForRoomIdle). It is -1 when service holds no room of room.
func appendWaitersOn(service *Service, room string) int {
	state := service.lockExistingState(room)
	if state == nil {
		return -1
	}
	defer service.unlockState(room, state)
	return state.appendWaiters
}

// unstoredOn is every update service's room of room lists as unstored (roomInstance.unstored),
// none when service holds no room of it.
func unstoredOn(service *Service, room string) []*queuedClass {
	live := service.srv.GetDoc(room)
	if live == nil {
		return nil
	}
	instance := service.instanceOf(live)
	if instance == nil {
		return nil
	}
	return instance.unstoredUpdates()
}

// flushAnswering is one reading of answeringAFlush: how many room queries of its own task A waits
// on, how many appends task B's gate holds, how many waiters task B's room counts on its appends
// (appendWaitersOn), and how many goroutines of the test binary a flush answer holds in its wait
// for its room's appends, -1 when the three counts did not hold and it was not read.
type flushAnswering struct {
	asking, held, waiters, storing int
}

func (r flushAnswering) String() string {
	return fmt.Sprintf("task A waits on %d room queries of its own, task B's gate holds %d appends, task B's room counts %d waiters on its appends (-1: no room), and %d flush answers of the test binary wait for their rooms' appends (-1: not read)",
		r.asking, r.held, r.waiters, r.storing)
}

// answeringAFlush reads whether task B is answering a flush of task A's by waiting for its held
// append: task A waits on a room query of its own (roomQueries.pending), task B's gate holds an
// append (gatedAppends), task B's room counts a waiter on its appends (appendWaitersOn), and a
// flush answer is inside its wait for its room's appends (awaitStored, on the goroutine
// roomQueries.query starts). Task B answers a flush only once every update its room applied
// before the query has been stored, which with the append held at the gate it cannot be before
// the gate opens; nothing else the tests that read this run beside it waits for task B's appends.
//
// The three counts also hold between task B taking the query and an answer that never waited
// reaching task A, a window a test that read them alone would open the gate in; no answer of
// such a task B is ever inside that wait. The goroutines are the test binary's, so another test's
// flush in its wait can stand for task B's: the gate then opens before task B's answer reaches
// that wait, and an answer that waits for the append still waits for it. They are read only once
// the counts hold, since a read copies every goroutine's stack.
func answeringAFlush(pair processPair) (flushAnswering, bool) {
	asking, _ := queriesAwaiting(pair.taskA)
	read := flushAnswering{asking: asking, held: int(pair.gateB.waiting.Load()), waiters: appendWaitersOn(pair.taskB, pair.artifactID), storing: -1}
	if read.asking == 0 || read.held == 0 || read.waiters <= 0 {
		return read, false
	}
	read.storing = goroutinesIn("docs.awaitStored(", "docs.(*roomQueries).query")
	return read, read.storing > 0
}

// awaitAnsweringAFlush waits until task B is answering a flush of task A's by waiting for its held
// append (answeringAFlush), and fails naming what if returned yields first: what asked for the
// flush - a query, a write, an anchor - came back while task B's append was held and before task B
// was seen answering its flush, so it never waited for the other process's room. returned is read
// after each reading, so the reading that ends the wait was taken while what had not returned.
func awaitAnsweringAFlush[T any](t *testing.T, pair processPair, what string, returned <-chan T) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("task B to answer the flush of %s by waiting for its held append", what), func() (flushAnswering, bool) {
		read, answering := answeringAFlush(pair)
		select {
		case early := <-returned:
			t.Fatalf("%s returned (%+v) while task B's append was held, before task B was seen answering its flush (%v): it never waited for the other process's room", what, early, read)
		default:
		}
		return read, answering
	})
}

// A flush is answered only once the other process's room has stored what it applied: task B's
// room applied bob's edit and holds its append at the gate, and task A's flush returns once the
// gate opens, with the edit stored and task B's answer saying it holds the room. It names no
// actors: only a share's asker reads them. The flush runs on a goroutine of its own, and the gate
// opens once task B is seen answering it by waiting for the append (answeringAFlush). Both
// processes run on a fake clock nothing moves, so task A's wait cannot run out: the answer it
// returns is task B's.
func TestAFlushWaitsForTheOtherProcessesHeldAppend(t *testing.T) {
	t.Parallel()
	pair := newQueryProcessesOn(t, nil, clocktest.New(time.Now()))
	bob := model.Actor{Kind: "user", ID: "bob"}
	pair.heldEditOnB(t, 1, bob, replaceRun("Bravo paragraph.", "Bravo paragraph, by bob."))
	if stored := storedMarkdown(t, pair.database, pair.artifactID); strings.Contains(stored, "by bob") {
		t.Fatalf("the store holds bob's edit %q while its append is held, so nothing here is tested", stored)
	}

	// As it returns, the flush records whether the gate had opened by then, and how many updates
	// task B's room still listed as unstored: one answered before its append was stored returns
	// with bob's edit listed there.
	type flushResult struct {
		roomQueryResult
		afterRelease bool
		unstored     int
	}
	var released atomic.Bool
	ctx := testwait.Context(t)
	result := make(chan flushResult, 1)
	go func() {
		answers, asked, err := pair.taskA.roomQueries.ask(ctx, pair.database.Pool, pair.artifactID, roomQueryFlush)
		result <- flushResult{roomQueryResult{answers, asked, err}, released.Load(), len(unstoredOn(pair.taskB, pair.artifactID))}
	}()
	awaitAnsweringAFlush(t, pair, "task A's flush", result)
	released.Store(true)
	pair.gateB.release()
	flushed := testwait.Receive(t, "task A's flush to return once task B's held append was let go", result)
	answers := flushed.answers
	if flushed.err != nil || !flushed.asked {
		t.Fatalf("task A's flush = asked %t, %v; want task B asked", flushed.asked, flushed.err)
	}
	if !flushed.afterRelease {
		t.Fatal("task A's flush returned before task B's held append was let go: it did not wait for the append")
	}
	if flushed.unstored != 0 {
		t.Fatalf("task A's flush returned while task B's room still listed %d updates as unstored: task B answered before it stored bob's edit", flushed.unstored)
	}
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

// A share is answered at once, appending nothing, with the updates the other process's room holds
// and the store does not - here bob's paragraph, whose append is under way and held at the gate -
// and an answer that large crosses in several notifications and is put back together whole. Both
// processes run on a fake clock nothing moves, so task A's wait cannot run out: the answer it
// returns came whole.
func TestAShareReturnsTheOtherProcessesInFlightAppend(t *testing.T) {
	t.Parallel()
	pair := newQueryProcessesOn(t, nil, clocktest.New(time.Now()))
	bob := model.Actor{Kind: "user", ID: "bob"}
	paragraph := "Bob's long paragraph " + strings.Repeat("with many words ", 1200) + "ends."
	pair.heldEditOnB(t, 1, bob, appendBlocks(t, paragraph+"\n"))

	answers, asked, err := pair.taskA.roomQueries.ask(testwait.Context(t), pair.database.Pool, pair.artifactID, roomQueryShare)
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

// deliverRoomQuery hands service's query lane one kind query about room from sender, as room
// sync does when the notification of it arrives (roomQueries.query), so a test of what answering
// it does waits on no notification.
func deliverRoomQuery(t *testing.T, service *Service, sender, room, kind string) {
	t.Helper()
	payload, err := json.Marshal(roomQuery{ID: uuid.NewString(), Sender: sender, Room: room, Kind: kind})
	if err != nil {
		t.Fatalf("encode the %s query: %v", kind, err)
	}
	service.roomQueries.query(context.Background(), string(payload))
}

// A room's browser appends linger for the room's next keystrokes before they go (roomAppendLinger),
// and a flush has roomQueryWait to answer in, spent by an asker holding whatever it asked the
// flush for. So a query of another process asks the room's appends to go before it waits for
// them, as a wait for the room's own appends does (waitForRoomIdle): every linger already
// waiting is woken, no update the room recorded before the query lingers any more, and none
// lingers while the answer waits (askRoomAppends). Both processes run on a fake clock nothing
// moves, so task B's wait to answer the flush cannot run out while the test reads it counted.
func TestARoomQueryOfAnotherProcessEndsAPendingBatchesLinger(t *testing.T) {
	t.Parallel()
	pair := newQueryProcessesOn(t, nil, clocktest.New(time.Now()))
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
	// Read on this goroutine before the query is handed over, which marks the room's appends asked
	// for on the same monotonic clock as it is handled (askRoomAppends): the check below is of
	// their order, which no load changes, and not of a span.
	asked := time.Now()

	deliverRoomQuery(t, pair.taskB, pair.taskA.ProcessID(), pair.artifactID, roomQueryFlush)

	testwait.Receive(t, "the query to wake task B's lingering appends (a batch of its keystrokes would hold the answer up for a linger)", lingering)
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

// Every update of a pending batch stays listed as its room instance's unstored work until its own
// append has returned, so a share answers a query that arrives while the batch is still to go with
// all of them: here the update whose append waits at the gate and the keystroke queued behind it,
// whose call has not taken it yet. Once the gate opens, both are stored once and the instance
// lists neither: a stored update is unlisted exactly once, by its own call. Both processes run on
// a fake clock nothing moves, so task A's wait cannot run out: the answer it returns came whole.
func TestAShareHoldsEveryQueuedUpdateOfAPendingBatch(t *testing.T) {
	t.Parallel()
	pair := newQueryProcessesOn(t, nil, clocktest.New(time.Now()))
	bob := model.Actor{Kind: "user", ID: "bob"}
	pair.heldEditOnB(t, 1, bob, appendBlocks(t, "Bob's first paragraph.\n"))
	editAsPeer(t, pair.taskB, pair.artifactID, appendBlocks(t, "Bob's second paragraph.\n"))

	answers, asked, err := pair.taskA.roomQueries.ask(testwait.Context(t), pair.database.Pool, pair.artifactID, roomQueryShare)
	if err != nil || !asked {
		t.Fatalf("task A's share = asked %t, %v; want task B asked", asked, err)
	}
	if len(answers) != 1 || !answers[0].holds || answers[0].tooLarge {
		t.Fatalf("task A's share answers = %+v, want task B's one, holding the room", answers)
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

// What a share holds past roomShareLimit is not sent: the answer says too_large, carries no
// updates, and the asker logs a WARN and judges without them. Both processes run on a fake clock
// nothing moves, so task A's wait cannot run out: the answer it returns came whole.
func TestAShareTooLargeForOneQueryAnswersTooLarge(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelWarn)
	pair := newQueryProcessesOn(t, logger, clocktest.New(time.Now()))
	pair.heldEditOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, strings.Repeat("Bob's huge paragraph. ", 4000)+"\n"))
	mark := logs.Len()

	answers, _, err := pair.taskA.roomQueries.ask(testwait.Context(t), pair.database.Pool, pair.artifactID, roomQueryShare)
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

// silentQuery is one reading of a query of task A's waiting on a member that never answers: how
// many room queries of its own task A waits on and the members they wait on, how many waiters task
// B's room counts on its appends (appendWaitersOn), and the fake's moment and every deadline
// pending on it, earliest first.
type silentQuery struct {
	queries int
	awaited []string
	waiters int
	now     time.Time
	armed   []time.Time
}

func readSilentQuery(pair processPair, pairClock *clocktest.Fake) silentQuery {
	read := silentQuery{waiters: appendWaitersOn(pair.taskB, pair.artifactID), now: pairClock.Now(), armed: pairClock.Armed()}
	read.queries, read.awaited = queriesAwaiting(pair.taskA)
	return read
}

func (r silentQuery) String() string {
	return fmt.Sprintf("task A waits on %d room queries of its own, on members %v; task B's room counts %d waiters on its appends (-1: no room); the fake at %s holds %v armed",
		r.queries, r.awaited, r.waiters, r.now.Format(time.RFC3339Nano), r.armed)
}

// dueBy is the deadlines of armed, earliest first, that a move of the fake to end fires.
func dueBy(armed []time.Time, end time.Time) []time.Time {
	due := 0
	for due < len(armed) && !armed[due].After(end) {
		due++
	}
	return armed[:due]
}

// A member that never answers - an older build, or a process that has just died - costs a query
// the wait and no more, and a WARN naming it. The silent member here holds the listener
// connection's name, which is all membership reads, and listens to nothing. Both processes run on
// a fake clock the test moves, task A's queries waiting production's roomQueryWait. Each query, on
// a goroutine of its own, is seen waiting on the silent member alone, task B's answer in, with its
// wait armed for roomQueryWait from the ask and no other deadline on the fake due by then; it has
// not returned, and once the fake reaches that deadline, with nothing else moved, it returns task
// B's answer.
//
// That reading sees the query not returned at one poll, and a query that stopped waiting early can
// return between that poll and the move. So the row also reads the product's own record of when
// it acted, which is on the fake: the WARN a query logs as it returns names the members that did
// not answer and how long it waited on the service's clock, which only the test moves. Right after
// each query returns, the lines logged since it was asked have to hold its kind's WARN naming the
// silent member alone and saying it waited roomQueryWait; a query that stopped waiting before the
// fake reached its wait's end says it waited less.
func TestAMemberThatNeverAnswersCostsTheWaitAndAWarn(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelWarn)
	pairClock := clocktest.New(time.Now())
	pair := newQueryProcessesOn(t, logger, pairClock)
	// Production's wait, which this test holds (roomQueryWait, where neither wait nor waitEach is
	// set): the pair's own is what is left of the shared wait, read at each ask (roomQueryTestWait,
	// newSeededProcessPairOnClock).
	pair.taskA.roomQueries.waitEach = nil
	silent := uuid.NewString()
	conn, err := pair.database.Pool.Dedicated(context.Background(), ListenerApplicationPrefix+silent)
	if err != nil {
		t.Fatalf("connect the silent member: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	mark := logs.Len()

	ctx := testwait.Context(t)
	for _, kind := range []string{roomQueryHolds, roomQueryFlush, roomQueryShare} {
		asked := pairClock.Now()
		end := asked.Add(roomQueryWait)
		// Task B's answer arms roomSyncSendTimeout on this fake as it is sent, and a flush's answer
		// its wait for the room's appends before that, and each is let go only as the answer's call
		// returns, which can be after task A read the answer (roomQueries.query, send). So the
		// reading also waits for task B to let go of both: the flush's wait once task B's room counts
		// no waiter on its appends (its cancel is deferred after its done, so it runs first), the
		// send's once nothing is armed at its deadline.
		sendBound := asked.Add(roomSyncSendTimeout)
		asking := logs.Len()
		result := askOnTheSide(ctx, pair.taskA, pair.database.Pool, pair.artifactID, kind)
		testwait.Until(t, fmt.Sprintf("%s: task A to wait on the silent member %s alone, task B's answer in, its wait for the answers armed at %v and no other deadline on the fake due by then, and task B to let go of its answer's bounds",
			kind, silent, end), func() (silentQuery, bool) {
			read := readSilentQuery(pair, pairClock)
			select {
			case early := <-result:
				t.Fatalf("%s returned %+v before the fake reached its wait's end at %v, with the silent member yet to answer; last read: %v", kind, early, end, read)
			default:
			}
			return read, read.queries == 1 && slices.Equal(read.awaited, []string{silent}) &&
				slices.EqualFunc(dueBy(read.armed, end), []time.Time{end}, time.Time.Equal) &&
				read.waiters <= 0 && !slices.ContainsFunc(read.armed, sendBound.Equal)
		})
		pairClock.Set(end)
		waited := testwait.Receive(t, kind+": task A's query to return once the fake reached its wait's end", result)
		if waited.err != nil || !waited.asked {
			t.Fatalf("%s: asked %t, %v; want the members asked", kind, waited.asked, waited.err)
		}
		if len(waited.answers) != 1 || waited.answers[0].process != pair.taskB.ProcessID() {
			t.Fatalf("%s answers = %+v, want task B's alone", kind, waited.answers)
		}
		warned := linesHolding(logs.String()[asking:], "did not answer a document room query")
		want := " room=" + pair.artifactID + " kind=" + kind + " members=[" + silent + "] waited=" + roomQueryWait.String() + "\n"
		if !strings.Contains(warned, want) {
			t.Fatalf("%s: task A logged %q since the query was asked; want its WARN naming the silent member alone and the %v it waited on the service's clock (%q)",
				kind, warned, roomQueryWait, want)
		}
	}
	if warned := linesHolding(logs.String()[mark:], "did not answer a document room query"); strings.Count(warned, silent) != 3 {
		t.Fatalf("task A logged %q; want a WARN naming the silent member for each of its three queries", warned)
	}
}

// A flush is never sent while the asker holds the document's advisory lock, which every other
// process's append waits on: it would wait out every member. The query reads the lock from the
// database, skips the flush at once and logs it at ERROR. Both processes run on a fake clock
// nothing moves, so a flush that was sent would wait for its answers with its query registered
// and its wait armed on the fake, and the test fails at the first reading that holds either.
func TestAFlushIsNeverSentUnderTheDocumentsAdvisoryLock(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelWarn)
	pairClock := clocktest.New(time.Now())
	pair := newQueryProcessesOn(t, logger, pairClock)
	// Production's wait (roomQueryWait, where neither wait nor waitEach is set), the deadline a sent
	// flush would arm.
	pair.taskA.roomQueries.waitEach = nil
	mark := logs.Len()
	ctx := context.Background()
	tx, err := pair.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, locked, err := readRoomQueryMembers(ctx, tx, pair.artifactID, true); err != nil || locked {
		t.Fatalf("before the lock, the members' read says locked %t, %v; want unlocked", locked, err)
	}
	if err := lockDocumentRoom(ctx, tx, pair.artifactID); err != nil {
		t.Fatalf("take the document's advisory lock: %v", err)
	}
	if _, locked, err := readRoomQueryMembers(ctx, tx, pair.artifactID, true); err != nil || !locked {
		t.Fatalf("under the lock, the members' read says locked %t, %v; want locked", locked, err)
	}
	if _, locked, err := readRoomQueryMembers(ctx, tx, uuid.NewString(), true); err != nil || locked {
		t.Fatalf("another document's lock read says locked %t, %v; want unlocked", locked, err)
	}

	sentWait := pairClock.Now().Add(roomQueryWait)
	result := askOnTheSide(testwait.Context(t), pair.taskA, tx, pair.artifactID, roomQueryFlush)
	var skipped roomQueryResult
	testwait.Until(t, "the flush under the lock to return", func() (string, bool) {
		select {
		case skipped = <-result:
			return "returned", true
		default:
		}
		queries, awaited := queriesAwaiting(pair.taskA)
		armed := pairClock.Armed()
		if queries > 0 || slices.ContainsFunc(armed, sentWait.Equal) {
			t.Fatalf("a flush under the lock was sent: task A waits on %d room queries (members %v), and the fake holds %v armed, a sent flush's wait due at %v; want it skipped at once",
				queries, awaited, armed, sentWait)
		}
		return fmt.Sprintf("not returned, with no room query of task A's waiting and no wait for answers armed (the fake holds %v)", armed), false
	})
	if skipped.err != nil || len(skipped.answers) != 0 {
		t.Fatalf("a flush under the lock = %+v, %v; want it skipped", skipped.answers, skipped.err)
	}
	if logged := linesHolding(logs.String()[mark:], "level=ERROR"); !strings.Contains(logged, "flush was asked for while holding") {
		t.Fatalf("a flush under the lock logged no ERROR; logged:\n%s", logs.String()[mark:])
	}
}

// An agent's write on task A inserts into a paragraph that bob, on task B, deletes while the
// write is open: task A's room never sees the delete, and task B's append of it waits at the gate.
// The write's version capture shares task B's unstored updates into a scratch copy of its fork and
// refuses the write as lost, naming everyone connected on either process - alice on task A, bob
// (in two tabs) on task B - once each, and not the writer, connected on task B too. The refused
// write leaves bob's delete to be stored, once the gate opens.
//
// Both processes run on a fake clock nothing moves (newQueryProcessesOn): the readers connected on
// either process cross the relay's sends, and the write's flush and its version's share wait on
// that fake for task B's answers. The write is held open on the shared wait's context
// (startEditInFlightOn, testwait.Context), so a call task B never answers ends at the shared
// wait's give-up and fails the test naming it, where one on startEditInFlight's context, which
// never ends, would wait to the test binary's own timeout.
func TestALostWriteNamesTheParticipantsOfEveryProcess(t *testing.T) {
	t.Parallel()
	pair := newQueryProcessesOn(t, nil, clocktest.New(time.Now()))
	alice := model.Actor{Kind: "user", ID: "alice"}
	bob := model.Actor{Kind: "user", ID: "bob"}
	if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task A's room: %v", err)
	}
	pair.taskA.addConnection(pair.artifactID, 1, alice)
	pair.taskB.addConnection(pair.artifactID, 2, bob)
	pair.taskB.addConnection(pair.artifactID, 3, lostEditAgent)

	edit := startEditInFlightOn(t, testwait.Context(t), pair.taskA, pair.artifactID, model.EditOp{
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

// Before a write forks, every other process holding the document's room stores what it applied:
// bob deleted the paragraph on task B, whose append is held, and an agent's edit of that paragraph
// through task A, which holds no room, waits for the append rather than forking a store without
// the delete, and is refused as an edit whose target is gone. The write runs on a goroutine of its
// own, and the gate opens once task B is seen answering the write's flush by waiting for the
// append (answeringAFlush). Both processes run on a fake clock nothing moves, so the write's wait
// for that answer cannot run out. The write runs on the shared wait's context (testwait.Context),
// so a flush task B never answers ends at the shared give-up and returns the write's connection to
// its pool, where a write on context.Background() would hold it to the test binary's own timeout.
func TestALiveWriteForksOnlyOnceTheOtherProcessHasStoredItsRoom(t *testing.T) {
	t.Parallel()
	pair := newQueryProcessesOn(t, nil, clocktest.New(time.Now()))
	pair.heldEditOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, withoutTopLevelBlock("Alpha paragraph."))
	written := make(chan error, 1)
	ctx := testwait.Context(t)
	go func() {
		_, err := joinedApplyOpsOn(ctx, pair.taskA, pair.artifactID, []model.EditOp{{Op: "replace", Find: "Alpha paragraph.", With: "Alpha edited."}}, lostEditAgent, nil)
		written <- err
	}()
	awaitAnsweringAFlush(t, pair, "the agent's write through task A", written)
	pair.gateB.release()
	err := testwait.Receive(t, "the agent's write through task A to end once task B's held append was let go", written)
	var gone *ErrQuoteNotFound
	if !errors.As(err, &gone) {
		t.Fatalf("the agent's edit through task A of the paragraph bob deleted on task B = %v, want ErrQuoteNotFound: the write forked a store without the delete", err)
	}
	if pair.taskA.roomHeld(pair.artifactID) {
		t.Fatal("the refused write left a room of the document on task A")
	}
}

// A write's verdict after its commit is judged on the document at the stored head: here the write
// went through task A, which holds no room, and bob deleted its paragraph on task B between the
// write's commit and its publish, with task B's append of the delete held. The second flush waits
// for that append, and the write's lost operations name the one bob removed. The write loads no
// room on task A, publishing into none.
//
// The write runs on a goroutine of its own, and every wait of the test is the test goroutine's: the
// write's hook parks it once it has committed, before its publish, until the test has made bob's
// delete and lets it go (letGo, which a test that ended first calls in its cleanup). The gate opens
// once task B is seen answering the publish's flush by waiting for the delete's append
// (answeringAFlush). Both processes run on a fake clock nothing moves, so neither the publish's
// wait for that answer nor its loss check's bound (publishedLossTimeout) runs out. The write runs
// on the shared wait's context (testwait.Context), which ends a flush task B never answers at the
// shared give-up.
func TestAPublishedWritesLossIsJudgedAtTheStoredHeadAfterTheOtherProcessFlushes(t *testing.T) {
	t.Parallel()
	pair := newQueryProcessesOn(t, nil, clocktest.New(time.Now()))
	bob := model.Actor{Kind: "user", ID: "bob"}
	committed, proceed := make(chan struct{}), make(chan struct{})
	var once sync.Once
	letGo := sync.OnceFunc(func() { close(proceed) })
	testcleanup.Add(t, letGo)
	pair.taskA.afterLiveCommit = func(string) {
		once.Do(func() {
			close(committed)
			<-proceed
		})
	}
	edited := make(chan publishedEdit, 1)
	ctx := testwait.Context(t)
	go func() {
		lost, verdict, err := committedEdit(ctx, pair.taskA, pair.artifactID, model.EditOp{Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph, extended."})
		edited <- publishedEdit{lost: lost, verdict: verdict, err: err}
	}()
	testwait.Until(t, "the agent's edit through task A to commit (its afterLiveCommit hook to run)", func() (string, bool) {
		select {
		case <-committed:
			return "committed", true
		default:
		}
		select {
		case got := <-edited:
			t.Fatalf("the agent's edit through task A ended (%+v) before its commit's hook ran", got)
		default:
		}
		return "not committed", false
	})
	// The write's first flush, asked as it joined, was answered before it committed; task B counts
	// its answer among its room's append waiters until that answer's call returns. Once it no
	// longer does, the waiter the wait below reads can only be the publish's flush.
	testwait.Until(t, "task B to let go of its answer to the write's first flush (the waiters task B's room counts on its appends, -1: no room)", func() (int, bool) {
		waiters := appendWaitersOn(pair.taskB, pair.artifactID)
		return waiters, waiters <= 0
	})
	pair.heldEditOnB(t, 1, bob, withoutFirstTopLevelBlock)
	letGo()
	awaitAnsweringAFlush(t, pair, "the agent's write's publish through task A", edited)
	pair.gateB.release()
	got := testwait.Receive(t, "the agent's edit through task A to return once its publish judged its loss (recordPublishedLoss)", edited)
	if got.err != nil {
		t.Fatal(got.err)
	}
	if !got.verdict || !reflect.DeepEqual(got.lost, []int{0}) {
		t.Fatalf("the published write's lost operations = %v (verdict %t), want [0]: bob's delete on task B removed its text", got.lost, got.verdict)
	}
	if pair.taskA.roomHeld(pair.artifactID) {
		t.Fatal("the cold write's publish loaded a room on task A")
	}
}

// publishedEdit is what committedEdit returned.
type publishedEdit struct {
	lost    []int
	verdict bool
	err     error
}

// committedEdit commits op as the agent's edit of artifactID through service on ctx and returns the
// published write's lost operations, whether it reached a verdict (Ledger.LostOps), and why the
// edit failed. It touches no t, so it runs off the test goroutine. The rollback does not run on
// ctx, so the connection goes back to the pool once ctx has ended.
func committedEdit(ctx context.Context, service *Service, artifactID string, op model.EditOp) (lost []int, verdict bool, err error) {
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("begin the edit: %w", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{op}, lostEditAgent, nil); err != nil {
		return nil, false, fmt.Errorf("the agent's edit: %w", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		return nil, false, fmt.Errorf("commit the agent's edit: %w", err)
	}
	lost, verdict = ledger.LostOps(artifactID)
	return lost, verdict, nil
}

// withoutFirstTopLevelBlock deletes the document's first top-level block, whatever its text: a
// browser's paragraph delete, made in a room that may or may not have taken in a write to it yet.
func withoutFirstTopLevelBlock(tree *pmdoc.Node) *pmdoc.Node {
	return &pmdoc.Node{Type: tree.Type, Attrs: tree.Attrs, Children: slices.Clone(tree.Children[1:])}
}

// A cold write's fork is read under the document's advisory lock, which its transaction takes with
// the head (readFork) and holds until it ends, so the other process cannot store an edit between
// that read and the write's appends: task B's browser edit, made while the write is open, waits on
// that lock, and the version the write renders holds the agent's edit and nothing of bob's. Once
// the write commits, bob's append lands on top of it and the stored document holds both. Read
// without that lock, the write's fork could miss an edit the other process stored under it, and
// the version recorded a cursor over text it did not hold.
//
// Both processes run on a fake clock nothing moves (newTestServiceInstanceOnClock): bob's
// connection on task B is a reader of the pair, which crosses the awareness relay's sends, whose
// bound runs on that clock (relayClock). Neither runs room sync, so no call here waits on that
// fake for an answer of the other's.
func TestAColdWritesVersionIsNotRacedByTheOtherProcessesAppend(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	pairClock := clocktest.New(time.Now())
	taskA, _ := newTestServiceInstanceOnClock(t, database, nil, pairClock)
	taskB, _ := newTestServiceInstanceOnClock(t, storetest.SecondProcess(t, database), nil, pairClock)
	seedServiceText(t, taskA, artifactID, lostEditDocument)
	if err := taskB.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load task B's room: %v", err)
	}
	waitForLandedAppends(t, taskB, artifactID)
	if taskA.roomHeld(artifactID) {
		t.Fatal("task A holds a room, so the write would not be cold")
	}

	edit := startEditInFlight(t, taskA, artifactID, model.EditOp{Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph, by the agent."})
	// Bob types on task B while the write is open: his room takes the edit at once, and its
	// append queues on the document's lock the write holds.
	taskB.addConnection(artifactID, 1, model.Actor{Kind: "user", ID: "bob"})
	if err := browserStyleWrite(taskB, artifactID, replaceRun("Bravo paragraph.", "Bravo paragraph, by bob."), make(chan struct{})); err != nil {
		t.Fatalf("bob's edit on task B: %v", err)
	}
	testwait.Until(t, "bob's append to queue on the document's advisory lock (advisory locks waited for)", func() (int, bool) {
		waiting := waitingAdvisoryLocks(t, database)
		return waiting, waiting > 0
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
	stored := testwait.Until(t, "bob's edit to be stored once the write let go of the lock (the stored document)", func() (string, bool) {
		stored := storedMarkdown(t, database, artifactID)
		return stored, strings.Contains(stored, "by bob")
	})
	if !strings.Contains(stored, "by the agent") {
		t.Fatalf("the stored document reads %q; want the agent's edit and bob's", stored)
	}
}

// An answer whose notification would pass the payload limit is split into numbered parts, the
// actors and then the updates spread across them, the last flagged; put back together, it is the
// answer that was split.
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
	// Parts may arrive in any order.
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
