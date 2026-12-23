package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The room's persistence reports, for each update ygo's persistence worker hands it, whether a
// committed transaction holds the update (StoreUpdateStored), and ygo answers a browser's edit as
// saved only once what the room integrated of it is reported stored (Server.AnswerOnceStored).
// The bytes a frame parks are outside the report: such a frame is answered 0 (ygo's
// AnswerParkedNotApplied) until they land. There is one row for each case of the rule.
// Stored: an update whose own append committed, an update whose class another writer's committed
// transaction stored (an earlier batch, a joined flush, a settlement, a published live write, a
// catch-up, a repair), and an update a writer's suppression slot took once that writer had stored
// it. Not stored: an update of a room that failed before its batch, of a run a closed issue
// refuses whole, past a closed issue's cut, whose slot a failed block-id backfill or a settlement
// that does not store its stamp left discarded, and an update whose append failed, which returns
// the error.
//
// Each row checks the report and its error, the rows of doc_updates that hold the update, and
// that the call left nothing of the update behind: no suppression slot queued, no class queued or
// listed unstored, no credit unlanded. It makes the same setup again, its twin, hands that one to
// StoreUpdateContext, and checks that it returns the error it always has: nil, but for a failed
// append and an update a fresh copy cannot decode.
// If this test fails because it is brittle, delete it.
func TestTheAdapterReportsEachUpdateAsStoredOrNot(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		stored, fails  bool
		appended, held int
		grows          int64
		arrange        func(t *testing.T) *verdictCall
	}{
		{name: "own-append", stored: true, appended: 1, held: 1, grows: 1, arrange: func(t *testing.T) *verdictCall {
			c := newVerdictCall(t)
			c.calls(c.keystroke(1, paragraphUpdate(), time.Now()))
			return c
		}},
		{name: "own-append-with-no-class", stored: true, appended: 1, held: 1, grows: 1, arrange: func(t *testing.T) *verdictCall {
			c := newVerdictCall(t)
			c.update = paragraphUpdate()
			return c
		}},
		{name: "slot-writer-stored-an-update-with-no-class", stored: true, held: 1, arrange: func(t *testing.T) *verdictCall {
			c := newVerdictCall(t)
			update := paragraphUpdate()
			c.commit(t, c.service.persistence, update)
			slot := c.service.prepareSuppressedPersistence(c.room)
			c.service.finishSuppressedPersistence(slot, update)
			c.update = update
			return c
		}},
		{name: "stored-by-an-earlier-batch", stored: true, held: 1, arrange: func(t *testing.T) *verdictCall {
			c := newVerdictCall(t)
			now := time.Now()
			first := c.keystroke(1, paragraphUpdate(), now)
			second := c.keystroke(2, paragraphUpdate(), now)
			if err := c.adapter.StoreUpdateContext(context.Background(), c.room, first.update); err != nil {
				t.Fatalf("the first keystroke's call: %v", err)
			}
			if !second.stored.Load() {
				t.Fatal("the first keystroke's batch did not store the second, so no earlier batch stored the update")
			}
			c.calls(second)
			return c
		}},
		{name: "stored-by-a-joined-flush", stored: true, held: 1, arrange: func(t *testing.T) *verdictCall {
			c := newVerdictCall(t)
			class := c.keystroke(1, paragraphUpdate(), time.Now())
			if err := joinedWrite(c.service, func(ctx context.Context) error {
				tx, _ := txFromContext(ctx)
				if err := lockDocumentRoom(ctx, tx, c.room); err != nil {
					return err
				}
				return ledgerFrom(ctx).flushThrough(ctx, tx, c.room, roomPoint{cursor: class.cursor, seq: class.seq})
			}); err != nil {
				t.Fatalf("the joined transaction's flush of the room: %v", err)
			}
			if !class.stored.Load() {
				t.Fatal("the joined transaction committed without marking the keystroke stored")
			}
			c.calls(class)
			return c
		}},
		{name: "stored-by-a-settlement", stored: true, held: 1, arrange: func(t *testing.T) *verdictCall {
			c := newVerdictCall(t)
			ctx := context.Background()
			if err := c.service.warmLiveDocument(ctx, c.room); err != nil {
				t.Fatalf("load the document's room: %v", err)
			}
			waitForLandedAppends(t, c.service, c.room)
			editLiveTree(t, c.service, c.room, appendBlocks(t, "Second.\n"))
			waitForLandedAppends(t, c.service, c.room)
			live := c.service.srv.GetDoc(c.room)
			if c.instance = c.service.instanceOf(live); c.instance == nil {
				t.Fatal("the resident room lists no instance")
			}
			_, point, _, err := c.service.readPoint(c.room, live)
			if err != nil {
				t.Fatalf("read the room: %v", err)
			}
			if point.seq == 0 || point.cursor != &c.instance.cursor {
				t.Fatalf("the room's read stands at position %d of instance %p, want a commit of instance %p", point.seq, point.cursor, &c.instance.cursor)
			}
			class := c.keystroke(point.seq, paragraphUpdate(), time.Now())
			settleNow(c.service, c.room)
			if !class.stored.Load() {
				t.Fatal("the settlement did not store the keystroke recorded at the point it read the room at")
			}
			c.calls(class)
			c.after = append(c.after, func(t *testing.T) {
				if err := c.service.Evict(context.Background(), c.room); err != nil {
					t.Fatalf("evict the room: %v", err)
				}
				waitForNoLiveDocument(t, c.service, c.room)
			})
			return c
		}},
		{name: "stored-by-a-live-write", stored: true, held: 1, arrange: func(t *testing.T) *verdictCall {
			c := newVerdictCall(t)
			update := paragraphUpdate()
			c.commit(t, c.service.persistence, update)
			slot := c.service.prepareSuppressedPersistence(c.room)
			c.service.finishSuppressedPersistence(slot, update)
			c.calls(c.writersUpdate(1, update, true))
			return c
		}},
		{name: "stored-by-a-catch-up", stored: true, held: 1, arrange: func(t *testing.T) *verdictCall {
			c := newVerdictCall(t)
			update := paragraphUpdate()
			c.commit(t, NewPgVersioned(c.database), update)
			slot := c.service.prepareSuppressedPersistence(c.room)
			c.service.finishSuppressedPersistence(slot, update)
			c.calls(c.writersUpdate(1, update, true))
			return c
		}},
		{name: "stored-by-a-repair", stored: true, appended: 1, held: 1, grows: 1, arrange: func(t *testing.T) *verdictCall {
			c := newVerdictCall(t)
			update := paragraphUpdate()
			slot := c.service.prepareSuppressedPersistence(c.room)
			c.service.recordSuppressedCommit(slot, update)
			c.calls(c.writersUpdate(1, update, false))
			c.meanwhile = func(t *testing.T, answered <-chan verdictAnswer) {
				c.awaitTaken(t, answered)
				c.commit(t, c.service.persistence, update)
				c.service.finishSuppressedPersistence(slot, update)
			}
			return c
		}},
		{name: "a-browser-deletion-with-a-repairs-bytes", stored: true, appended: 1, held: 2, grows: 1, arrange: func(t *testing.T) *verdictCall {
			c := newVerdictCall(t)
			repaired := paragraphUpdate()
			slot := c.service.prepareSuppressedPersistence(c.room)
			c.service.recordSuppressedCommit(slot, repaired)
			c.writersUpdate(1, repaired, false)
			c.commit(t, c.service.persistence, repaired)
			c.service.finishSuppressedPersistence(slot, repaired)
			c.calls(c.keystroke(2, bytes.Clone(repaired), time.Now()))
			c.after = append(c.after, func(t *testing.T) {
				if err := c.adapter.StoreUpdateContext(context.Background(), c.room, repaired); err != nil {
					t.Fatalf("the repair's own call: %v", err)
				}
			})
			return c
		}},
		{name: "room-failed-at-entry", arrange: func(t *testing.T) *verdictCall {
			c := newVerdictCall(t)
			c.calls(c.keystroke(1, paragraphUpdate(), time.Now()))
			c.holdEviction(t)
			c.fail("the test fails the room before the keystroke's call")
			return c
		}},
		{name: "room-failed-while-waiting-on-a-slot", arrange: func(t *testing.T) *verdictCall {
			c := newVerdictCall(t)
			c.service.prepareSuppressedPersistence(c.room)
			c.calls(c.keystroke(1, paragraphUpdate(), time.Now()))
			c.holdEviction(t)
			c.meanwhile = func(t *testing.T, answered <-chan verdictAnswer) {
				c.awaitTaken(t, answered)
				c.fail("the test fails the room while the keystroke's call waits on a slot")
			}
			return c
		}},
		{name: "repair-slot-purged-by-a-room-failure", arrange: func(t *testing.T) *verdictCall {
			c := newVerdictCall(t)
			update := paragraphUpdate()
			slot := c.service.prepareSuppressedPersistence(c.room)
			c.service.recordSuppressedCommit(slot, update)
			c.calls(c.writersUpdate(1, update, false))
			c.holdEviction(t)
			c.meanwhile = func(t *testing.T, answered <-chan verdictAnswer) {
				c.awaitTaken(t, answered)
				c.fail("the test fails the room before the repair's writer stores the repair")
			}
			return c
		}},
		{name: "room-failed-during-the-linger", arrange: func(t *testing.T) *verdictCall {
			c := newVerdictCall(t)
			c.calls(c.keystroke(1, paragraphUpdate(), time.Now().Add(time.Minute)))
			c.holdEviction(t)
			testcleanup.Add(t, func() { c.service.askRoomAppends(c.room)() })
			c.meanwhile = func(t *testing.T, answered <-chan verdictAnswer) {
				c.awaitLinger(t, answered)
				c.fail("the test fails the room while the keystroke's call lingers")
				c.service.askRoomAppends(c.room)()
			}
			return c
		}},
		{name: "room-failed-after-the-linger-before-the-batch", arrange: func(t *testing.T) *verdictCall {
			c := newVerdictCall(t)
			c.calls(c.keystroke(1, paragraphUpdate(), time.Now().Add(-roomAppendLinger)))
			var failed atomic.Bool
			c.service.afterStateLookup = func(room string) {
				if room != c.room || failed.Load() || !readsABatchsPosition() || !failed.CompareAndSwap(false, true) {
					return
				}
				c.fail("the test fails the room as the keystroke's call reads its batch's position")
			}
			c.after = append(c.after, func(t *testing.T) {
				if !failed.Load() {
					t.Fatal("the keystroke's call never read its batch's position (roomBatchThrough), so the room never failed before its batch")
				}
			})
			c.holdEviction(t)
			return c
		}},
		{name: "issue-closed-refuses-the-run-whole", arrange: func(t *testing.T) *verdictCall {
			c := newVerdictCall(t)
			writeIssueClosedAgo(t, c.database, "DOC-1", closeMargin+30*time.Second)
			c.calls(c.keystroke(1, paragraphUpdate(), time.Now()))
			return c
		}},
		{name: "issue-closed-refuses-the-update-with-no-class", arrange: func(t *testing.T) *verdictCall {
			c := newVerdictCall(t)
			writeIssueClosedAgo(t, c.database, "DOC-1", closeMargin+30*time.Second)
			c.adapter.store = failingVersionedStore{
				VersionedStore: c.service.persistence,
				appendErr:      fmt.Errorf("%w: the store refuses an update its issue's close no longer admits", ErrIssueClosed),
			}
			c.update = paragraphUpdate()
			return c
		}},
		{name: "own-class-in-the-cut", grows: 1, arrange: func(t *testing.T) *verdictCall {
			c := newVerdictCall(t)
			writeIssueClosedAgo(t, c.database, "DOC-1", closeMargin+30*time.Second)
			now := time.Now()
			inTime := c.keystroke(1, paragraphUpdate(), now.Add(-time.Minute))
			c.calls(c.keystroke(2, paragraphUpdate(), now))
			c.after = append(c.after, func(t *testing.T) {
				if !inTime.stored.Load() {
					t.Fatal("B's call did not store A, so its batch's run held nothing the gate cut B from")
				}
				if err := c.adapter.StoreUpdateContext(context.Background(), c.room, inTime.update); err != nil {
					t.Fatalf("A's call: %v", err)
				}
			})
			return c
		}},
		{name: "discarded-block-id-backfill-slot", arrange: func(t *testing.T) *verdictCall {
			c := newVerdictCall(t)
			stamp := paragraphUpdate()
			slot := c.service.prepareSuppressedPersistence(c.room)
			c.service.recordSuppressedCommit(slot, stamp)
			c.calls(c.writersUpdate(1, stamp, false))
			c.meanwhile = func(t *testing.T, answered <-chan verdictAnswer) {
				c.awaitTaken(t, answered)
				c.service.discardSuppressedPersistence(c.room, slot)
			}
			c.after = append(c.after, func(t *testing.T) {
				c.fail("the backfill's store write of its stamp failed")
				c.awaitRecovery(t)
			})
			return c
		}},
		{name: "discarded-settlement-stamp-slot", arrange: func(t *testing.T) *verdictCall {
			c := newVerdictCall(t)
			stamp := paragraphUpdate()
			slot := c.service.prepareSuppressedPersistence(c.room)
			c.service.recordSuppressedCommit(slot, stamp)
			c.calls(c.writersUpdate(1, stamp, false))
			c.meanwhile = func(t *testing.T, answered <-chan verdictAnswer) {
				c.awaitTaken(t, answered)
				c.service.discardSuppressedPersistence(c.room, slot)
			}
			return c
		}},
		{name: "append-failed", fails: true, arrange: func(t *testing.T) *verdictCall {
			c := newVerdictCall(t)
			failDocumentCommits(t, c.database, c.room)
			c.calls(c.keystroke(1, paragraphUpdate(), time.Now()))
			c.after = append(c.after, func(t *testing.T) {
				c.awaitRecovery(t)
				if _, err := c.database.Pool.Exec(context.Background(), `drop trigger fail_document_commit on doc_updates`); err != nil {
					t.Fatalf("drop the commit-failing trigger: %v", err)
				}
			})
			return c
		}},
		{name: "undecodable-update", fails: true, arrange: func(t *testing.T) *verdictCall {
			c := newVerdictCall(t)
			undecodable := []byte{0xde, 0xad, 0xbe, 0xef}
			if err := crdt.ApplyUpdateV1(newDocumentCopy(), undecodable, nil); err == nil {
				t.Fatal("a fresh copy decodes the bytes the row hands on as undecodable")
			}
			c.calls(c.keystroke(1, undecodable, time.Now()))
			c.after = append(c.after, c.awaitRecovery)
			return c
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			twin := row.arrange(t)
			twinOutcome := twin.hand(t, func() (bool, error) {
				return false, twin.adapter.StoreUpdateContext(ctx, twin.room, twin.update)
			})
			c := row.arrange(t)
			report := c.hand(t, func() (bool, error) { return c.adapter.StoreUpdateStored(ctx, c.room, c.update) })
			if report.stored != row.stored {
				t.Errorf("StoreUpdateStored reported stored %t, want %t", report.stored, row.stored)
			}
			switch {
			case !row.fails && report.err != nil:
				t.Errorf("StoreUpdateStored returned the error %v, want none", report.err)
			case row.fails && report.err == nil:
				t.Error("StoreUpdateStored returned no error, want the failed call's")
			}
			switch {
			case !row.fails && twinOutcome.err != nil:
				t.Errorf("StoreUpdateContext returned the error %v on the twin, want none", twinOutcome.err)
			case row.fails && (twinOutcome.err == nil || report.err == nil || twinOutcome.err.Error() != report.err.Error()):
				t.Errorf("StoreUpdateContext returned the error %v on the twin, want the one StoreUpdateStored returned (%v)", twinOutcome.err, report.err)
			}
			if report.appended != row.appended || report.held != row.held || report.grew != row.grows {
				t.Errorf("the document gained %d rows of doc_updates holding the update while the call ran, %d hold it after the call, and its stored head moved by %d; want %d, %d and %d",
					report.appended, report.held, report.grew, row.appended, row.held, row.grows)
			}
			c.requireNothingLeft(t)
		})
	}
}

type verdictCall struct {
	service   *Service
	database  *store.Store
	adapter   *servicePersistenceAdapter
	room      string
	instance  *roomInstance
	update    []byte
	class     *queuedClass
	record    *roomState
	meanwhile func(t *testing.T, answered <-chan verdictAnswer)
	after     []func(t *testing.T)
}

type verdictAnswer struct {
	stored bool
	err    error
}

type verdictOutcome struct {
	verdictAnswer
	grew     int64
	appended int
	held     int
}

func newVerdictCall(t *testing.T) *verdictCall {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n")
	service.addConnection(artifactID, 1, model.Actor{Kind: "user", ID: "alice"})
	testcleanup.Add(t, func() {
		service.purgeSuppressedPersistence(artifactID)
		service.removeConnection(artifactID, 1)
	})
	head := storedHead(t, database, artifactID)
	instance := &roomInstance{}
	instance.hold.loaded = head
	instance.cursor.through = head
	return &verdictCall{
		service:  service,
		database: database,
		adapter:  &servicePersistenceAdapter{store: service.persistence, service: service},
		room:     artifactID,
		instance: instance,
	}
}

func (c *verdictCall) keystroke(seq uint64, update []byte, observed time.Time) *queuedClass {
	class := c.service.queueUpdateClass(c.room, update, documentUpdateClass{
		seq:            seq,
		contentChanged: true,
		durable:        true,
		credit:         c.service.creditContentChange(c.room, &browserOrigin{}, &c.instance.hold, nil),
		cursor:         &c.instance.cursor,
		observed:       observed,
		instance:       c.instance,
	}, false)
	c.instance.listUnstored(class)
	return class
}

func (c *verdictCall) writersUpdate(seq uint64, update []byte, durable bool) *queuedClass {
	return c.service.queueUpdateClass(c.room, update, documentUpdateClass{
		seq:            seq,
		contentChanged: true,
		durable:        durable,
		cursor:         &c.instance.cursor,
		observed:       time.Now(),
	}, true)
}

func (c *verdictCall) commit(t *testing.T, writer VersionedStore, update []byte) {
	t.Helper()
	version, err := writer.AppendUpdate(context.Background(), c.room, update)
	if err != nil {
		t.Fatalf("store the writer's update: %v", err)
	}
	advanceRoomCursor(&c.instance.cursor, version)
}

func (c *verdictCall) calls(class *queuedClass) {
	c.update, c.class, c.record = class.update, class, c.service.room(c.room)
}

func (c *verdictCall) fail(cause string) {
	c.service.failRoom(c.room, errors.New(cause))
}

func (c *verdictCall) holdEviction(t *testing.T) {
	t.Helper()
	release := make(chan struct{})
	var once sync.Once
	let := func() { once.Do(func() { close(release) }) }
	testcleanup.Add(t, let)
	c.service.beforeFailedEviction = func(room string) {
		if room == c.room {
			<-release
		}
	}
	c.after = append(c.after, func(t *testing.T) {
		let()
		c.awaitRecovery(t)
	})
}

func (c *verdictCall) awaitRecovery(t *testing.T) {
	t.Helper()
	if err := c.service.awaitRoomRecovery(testwait.Context(t), c.room); err != nil {
		t.Fatalf("wait for the failed room's eviction: %v", err)
	}
}

func (c *verdictCall) awaitTaken(t *testing.T, answered <-chan verdictAnswer) {
	t.Helper()
	waitFor(t, roomWait(t), "the adapter's call to take its update's class", func() bool {
		requireUnanswered(t, answered, "took its update's class")
		c.record.mu.Lock()
		defer c.record.mu.Unlock()
		return c.class.handed
	})
}

func (c *verdictCall) awaitLinger(t *testing.T, answered <-chan verdictAnswer) {
	t.Helper()
	waitFor(t, roomWait(t), "the adapter's call to linger before its batch", func() bool {
		requireUnanswered(t, answered, "lingered before its batch")
		c.record.mu.Lock()
		defer c.record.mu.Unlock()
		return c.record.appendLinger.ch != nil
	})
}

func requireUnanswered(t *testing.T, answered <-chan verdictAnswer, what string) {
	t.Helper()
	select {
	case answer := <-answered:
		t.Fatalf("the adapter's call returned (stored %t, error %v) before it %s", answer.stored, answer.err, what)
	default:
	}
}

func readsABatchsPosition() bool {
	stack := make([]byte, 64<<10)
	return bytes.Contains(stack[:runtime.Stack(stack, false)], []byte(".roomBatchThrough("))
}

func (c *verdictCall) hand(t *testing.T, call func() (bool, error)) verdictOutcome {
	t.Helper()
	head, rows := storedHead(t, c.database, c.room), c.rowsHolding(t)
	var answer verdictAnswer
	if c.meanwhile == nil {
		answer.stored, answer.err = call()
	} else {
		answered := make(chan verdictAnswer, 1)
		go func() {
			stored, err := call()
			answered <- verdictAnswer{stored: stored, err: err}
		}()
		c.meanwhile(t, answered)
		answer = testwait.Receive(t, "the adapter's call to return", answered)
	}
	held := c.rowsHolding(t)
	outcome := verdictOutcome{verdictAnswer: answer, grew: storedHead(t, c.database, c.room) - head, appended: held - rows, held: held}
	for _, step := range c.after {
		step(t)
	}
	return outcome
}

func (c *verdictCall) rowsHolding(t *testing.T) int {
	t.Helper()
	var rows int
	if err := c.database.Pool.QueryRow(context.Background(), `
		select count(*) from doc_updates where artifact_id = $1 and update = $2
	`, c.room, c.update).Scan(&rows); err != nil {
		t.Fatalf("read the document's rows of the update: %v", err)
	}
	return rows
}

func (c *verdictCall) requireNothingLeft(t *testing.T) {
	t.Helper()
	requireSlotsQueued(t, c.service, c.room, 0)
	if c.class == nil {
		return
	}
	records := []*roomState{c.record}
	if now := c.service.lockExistingState(c.room); now != nil {
		c.service.unlockState(c.room, now)
		records = append(records, now)
	}
	for _, record := range records {
		record.mu.Lock()
		queued := slices.Contains(record.updateClasses, c.class)
		record.mu.Unlock()
		if queued {
			t.Error("a record of the room still queues the update's class")
		}
	}
	if instance := c.class.instance; instance != nil && slices.Contains(instance.unstoredUpdates(), c.class) {
		t.Error("the update's room instance still lists it as unstored")
	}
	if credit := c.class.credit; credit != nil {
		credit.state.mu.Lock()
		landed := credit.done
		credit.state.mu.Unlock()
		if !landed {
			t.Error("the update's credit never landed")
		}
	}
}
