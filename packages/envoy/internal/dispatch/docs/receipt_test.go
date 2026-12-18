package docs

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	"github.com/reearth/ygo/provider/websocket"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A receipt - the SyncStatus of 1 that tells a page the server took a frame it sent - comes only
// once Postgres holds the frame's edits, the bytes it parked included, and every edit the room
// held unstored when the SyncStatus was offered (send_hold.go, holdAnswerLocked). The page deletes
// a saved row on that receipt alone, so a receipt that comes early loses the row's edit. A frame
// whose bytes park waits for a part the room has not applied, so it gets no receipt at all: it is
// answered 0 (INFRA-9179 R1, R2), once its parked bytes are stored too.
//
// Each row watches its sockets' SyncStatus messages and Pongs in the order they arrive
// (answerWatch) and asks of each SyncStatus of 1 whether doc_updates held what it answers for
// when it came. A Ping the room answers ahead of a SyncStatus it holds shows both that the read
// loop is free and that the SyncStatus had not gone by then, with no clock.

// receiptPairingFixtureEnv names the file the pairing row writes the SyncStatus messages its
// read-only socket received to, the page's test of the same pairing reads
// (packages/proof-editor/tests/fixtures/receipt-pairing.json). The row writes nothing unless it
// names one, so a run of the package's tests leaves the fixture alone.
const receiptPairingFixtureEnv = "DISPATCH_CAPTURE_RECEIPT_PAIRING"

// answerEvent is one message an answerWatch read: a SyncStatus, with its flag and its bytes, or a
// Pong.
type answerEvent struct {
	pong    bool
	status  uint64
	message []byte
}

// answerWatch is what one socket received of the answers to what it sent, in the order they came,
// and how the socket ended.
type answerWatch struct {
	mu     sync.Mutex
	events []answerEvent
	ended  error
}

// watchAnswers reads connection until it ends, on a goroutine of its own.
func watchAnswers(connection *gws.Conn) *answerWatch {
	watch := &answerWatch{}
	go func() {
		for {
			_, message, err := connection.ReadMessage()
			if err != nil {
				watch.mu.Lock()
				watch.ended = err
				watch.mu.Unlock()
				return
			}
			decoder := encoding.NewDecoder(message)
			if _, err := decoder.ReadVarString(); err != nil {
				continue
			}
			tag, err := decoder.ReadVarUint()
			if err != nil {
				continue
			}
			switch tag {
			case hocuspocusPong:
				watch.mu.Lock()
				watch.events = append(watch.events, answerEvent{pong: true})
				watch.mu.Unlock()
			case hocuspocusSyncStatus:
				status, err := decoder.ReadVarUint()
				if err != nil {
					continue
				}
				watch.mu.Lock()
				watch.events = append(watch.events, answerEvent{status: status, message: slices.Clone(message)})
				watch.mu.Unlock()
			}
		}
	}()
	return watch
}

// statuses is every SyncStatus the socket has received, in order.
func (w *answerWatch) statuses() []answerEvent {
	w.mu.Lock()
	defer w.mu.Unlock()
	var statuses []answerEvent
	for _, event := range w.events {
		if !event.pong {
			statuses = append(statuses, event)
		}
	}
	return statuses
}

func (w *answerWatch) end() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.ended
}

// within waits at most a minute, as testwait.Eventually does, until read holds, and returns what
// it read. Where it gives up, the test fails with the last value read: a wait that cannot end
// fails the row rather than holding the package until the binary's deadline, as testwait.Until
// would.
func within[T any](t *testing.T, what string, read func() (T, bool)) T {
	t.Helper()
	var last T
	held := false
	defer func() {
		if !held {
			t.Logf("%s: last read: %+v", what, last)
		}
	}()
	testwait.Eventually(t, what, func() bool {
		var ok bool
		last, ok = read()
		return ok
	})
	held = true
	return last
}

// receiveWithin is within for one receive from ch: a value, or the close of ch.
func receiveWithin[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	return within(t, what, func() (T, bool) {
		select {
		case value := <-ch:
			return value, true
		default:
			var none T
			return none, false
		}
	})
}

// pingAnsweredFirst sends a Ping on connection, waits for the room's Pong, and fails the test
// with fault when a SyncStatus of 1 reached the socket before that Pong. ygo lets a Pong pass the
// messages a socket holds, so the Pong comes while a held SyncStatus still waits, and it comes only
// once the socket's read loop has read the Ping: what names that read, and the wait fails on it
// after a minute when the read loop is blocked.
func (w *answerWatch) pingAnsweredFirst(t *testing.T, connection *gws.Conn, artifactID, what, fault string) {
	t.Helper()
	w.mu.Lock()
	before := len(w.events)
	w.mu.Unlock()
	writeHocuspocusFrame(t, connection, artifactID, hocuspocusPing, nil)
	pongAt := within(t, what, func() (int, bool) {
		w.mu.Lock()
		defer w.mu.Unlock()
		for index := before; index < len(w.events); index++ {
			if w.events[index].pong {
				return index, true
			}
		}
		return len(w.events), w.ended != nil
	})
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ended != nil && !slices.ContainsFunc(w.events[before:], func(event answerEvent) bool { return event.pong }) {
		t.Fatalf("%s: the socket ended before the room's Pong: %v", what, w.ended)
	}
	for _, event := range w.events[:pongAt] {
		if !event.pong && event.status == 1 {
			t.Fatalf("%s", fault)
		}
	}
}

// awaitStatus waits until the socket has received n SyncStatus messages and returns the nth's
// flag. It fails the test where the socket ends first.
func (w *answerWatch) awaitStatus(t *testing.T, n int, what string) uint64 {
	t.Helper()
	statuses := within(t, what, func() ([]answerEvent, bool) {
		statuses := w.statuses()
		if len(statuses) < n {
			if ended := w.end(); ended != nil {
				t.Fatalf("%s: the socket ended after %d SyncStatus messages: %v", what, len(statuses), ended)
			}
		}
		return statuses, len(statuses) >= n
	})
	return statuses[n-1].status
}

// requireClosedWithNoReceipt waits for the socket to end, and fails the test unless the server
// closed it with code having sent it no SyncStatus of 1.
func (w *answerWatch) requireClosedWithNoReceipt(t *testing.T, who string, code int) {
	t.Helper()
	within(t, fmt.Sprintf("the server to close %s", who), func() (string, bool) {
		ended := w.end()
		return fmt.Sprintf("%v", ended), ended != nil
	})
	if slices.ContainsFunc(w.statuses(), func(event answerEvent) bool { return event.status == 1 }) {
		t.Fatalf("no SyncStatus 1 arrives: %s received a SyncStatus of 1 for an edit whose store failed", who)
	}
	var closed *gws.CloseError
	if ended := w.end(); !errors.As(ended, &closed) || closed.Code != code {
		t.Fatalf("its socket is closed with %d: %s ended with %v", code, who, ended)
	}
}

// requireClosedWithNoAnswer waits for the socket to end, and fails the test unless the server
// closed it with code having sent it no SyncStatus at all, 0 or 1: the hold keeps every SyncStatus
// of an instance whose store failed for good, and the close drops it. A frame whose bytes park is
// answered 0 (INFRA-9179 R1, R2), so a hold that let that answer go after the failure shows here,
// where a check for a 1 alone would pass.
func (w *answerWatch) requireClosedWithNoAnswer(t *testing.T, who string, code int) {
	t.Helper()
	within(t, fmt.Sprintf("the server to close %s", who), func() (string, bool) {
		ended := w.end()
		return fmt.Sprintf("%v", ended), ended != nil
	})
	if statuses := w.statuses(); len(statuses) > 0 {
		flags := make([]uint64, len(statuses))
		for index, event := range statuses {
			flags[index] = event.status
		}
		t.Fatalf("no SyncStatus arrives: %s received the SyncStatus flags %v for an edit whose store failed", who, flags)
	}
	var closed *gws.CloseError
	if ended := w.end(); !errors.As(ended, &closed) || closed.Code != code {
		t.Fatalf("its socket is closed with %d: %s ended with %v", code, who, ended)
	}
}

// parkedOnlyEdit is an edit of client that waits for one the room never received - the client's
// first insert into the text "t", which it leaves out - so the room's apply parks all of it and
// integrates nothing. text is what it inserts.
func parkedOnlyEdit(client crdt.ClientID, text string) []byte {
	other := crdt.New(crdt.WithClientID(client))
	otherText := other.GetText("t")
	other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 0, "base", nil) })
	atBase := other.StateVector()
	other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 4, text, nil) })
	return crdt.EncodeStateAsUpdateV1(other, atBase)
}

// parkedEditBase is the insert parkedOnlyEdit of client leaves out, the client's first: its apply
// lands what the parked edit guarded.
func parkedEditBase(client crdt.ClientID) []byte {
	other := crdt.New(crdt.WithClientID(client))
	otherText := other.GetText("t")
	other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 0, "base", nil) })
	return crdt.EncodeStateAsUpdateV1(other, nil)
}

// parkedDeletion is a deletion of client's first insert into the text "t", which the room never
// received: the room's apply parks the deletion as ordinary parked bytes, since a judged apply
// guards inserts and never a deletion (ygo crdt/guarded.go), and integrates nothing.
func parkedDeletion(client crdt.ClientID) []byte {
	other := crdt.New(crdt.WithClientID(client))
	otherText := other.GetText("t")
	other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 0, "gone", nil) })
	inserted := other.StateVector()
	other.Transact(func(txn *crdt.Transaction) { otherText.Delete(txn, 0, 4) })
	return crdt.EncodeStateAsUpdateV1(other, inserted)
}

// parkedDeletionTarget is the insert parkedDeletion of client deletes: its apply drains the parked
// deletion.
func parkedDeletionTarget(client crdt.ClientID) []byte {
	other := crdt.New(crdt.WithClientID(client))
	otherText := other.GetText("t")
	other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 0, "gone", nil) })
	return crdt.EncodeStateAsUpdateV1(other, nil)
}

// storeHoldsDeletionOf reports whether a doc_updates row of the rig's document deletes a struct
// of client.
func (r *storeHoldRig) storeHoldsDeletionOf(client crdt.ClientID) (bool, error) {
	rows, err := r.database.Pool.Query(context.Background(),
		`select update from doc_updates where artifact_id = $1 order by version`, r.artifactID)
	if err != nil {
		return false, err
	}
	updates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([]byte, error) {
		var update []byte
		return update, row.Scan(&update)
	})
	if err != nil {
		return false, err
	}
	for _, update := range updates {
		ids, err := crdt.ContentIDsFromUpdateV1(update)
		if err != nil {
			return false, err
		}
		if slices.Contains(ids.Deletes.Clients(), client) {
			return true, nil
		}
	}
	return false, nil
}

// integratedAndParkedEdit is a paragraph of paragraphText the room integrates, merged with an
// edit of client 8 that only parks (parkedOnlyEdit of parkedText).
func (r *storeHoldRig) integratedAndParkedEdit(t *testing.T, paragraphText, parkedText string) []byte {
	t.Helper()
	live := r.service.srv.GetDoc(r.artifactID)
	if live == nil {
		t.Fatal("the room is not resident, so no peer edit of it can be made")
	}
	_, paragraph := peerEdit(t, live, appendBlocks(t, paragraphText+"\n"))
	mixed, err := crdt.MergeUpdatesV1(paragraph, parkedOnlyEdit(8, parkedText))
	if err != nil {
		t.Fatalf("merge the paragraph with the parked edit: %v", err)
	}
	return mixed
}

// requireParked fails the test unless the room parked or guarded something, without which a row
// of parked bytes tests nothing. A page's update that waits for an edit the room lacks is guarded
// (#8370's judged apply), and its bytes are queued and stored as parked bytes are (classifyDrained,
// storeParkedEntry), so both count.
func (r *storeHoldRig) requireParked(t *testing.T) {
	t.Helper()
	live := r.service.srv.GetDoc(r.artifactID)
	if live == nil {
		t.Fatal("the room is not resident")
	}
	if pending := live.PendingStats(); pending.Items+pending.Guarded == 0 {
		t.Fatalf("the room parked nothing (%+v), so nothing here is tested", pending)
	}
}

// awaitParkedTaken waits until the room's appender has taken every entry of parked bytes the room
// queued and the live instance has queued at least entries of them, none of which is stored yet:
// the appender holds them, which parked_append_pause keeps it doing.
func (r *storeHoldRig) awaitParkedTaken(t *testing.T, entries uint64) {
	t.Helper()
	within(t, fmt.Sprintf("the room's appender to take %d entries of parked bytes and hold them", entries), func() (string, bool) {
		queued := 0
		if state := r.service.lockExistingState(r.artifactID); state != nil {
			queued = len(state.parked)
			r.service.unlockState(r.artifactID, state)
		}
		instance := r.service.liveInstance(r.artifactID)
		if instance == nil {
			return "the room holds no instance", false
		}
		instance.unstoredMu.Lock()
		taken, stored := instance.delivery.parkedQueued, instance.delivery.parkedStored
		instance.unstoredMu.Unlock()
		return fmt.Sprintf("%d waiting in the room's queue, %d queued by the instance, %d stored", queued, taken, stored),
			queued == 0 && taken >= entries && stored == 0
	})
}

// requireNotStored fails the test where doc_updates holds text.
func (r *storeHoldRig) requireNotStored(t *testing.T, text, why string) {
	t.Helper()
	if held, err := r.storeHolds(text); err != nil || held {
		t.Fatalf("doc_updates holds %q (%v) %s, so the row tests nothing", text, err, why)
	}
}

// requireStored fails the test unless doc_updates holds text, naming fault.
func (r *storeHoldRig) requireStored(t *testing.T, text, fault string) {
	t.Helper()
	held, err := r.storeHolds(text)
	if err != nil {
		t.Fatalf("read doc_updates for %q: %v", text, err)
	}
	if !held {
		t.Fatalf("%s: doc_updates holds no update carrying %q", fault, text)
	}
}

// readOnlySocket is a page's socket the room admits read-only: its token names a schema version
// the server does not serve.
func (r *storeHoldRig) readOnlySocket(t *testing.T) *gws.Conn {
	t.Helper()
	connection := mustDialPage(t, r.serverURL, r.artifactID, page(0, -1))
	if tokenWritable(t, connection, r.artifactID, "0") {
		t.Fatal("the room admitted a page of schema version 0 read-write")
	}
	return connection
}

// awaitHeldVerdict waits until the hold holds a SyncStatus it was offered for the room's sockets
// (Service.HoldVerdicts), the frame's a row is about to fail: a failure armed before ygo offers
// that SyncStatus would leave the hold nothing to drop, and the row nothing to read.
func (r *storeHoldRig) awaitHeldVerdict(t *testing.T) {
	t.Helper()
	within(t, "the hold to hold the frame's SyncStatus", func() ([]HoldVerdict, bool) {
		verdicts, err := r.service.HoldVerdicts(r.artifactID)
		if err != nil {
			t.Fatalf("read the hold's verdicts: %v", err)
		}
		return verdicts, slices.ContainsFunc(verdicts, func(verdict HoldVerdict) bool { return verdict.Verdict == HoldVerdictHeld })
	})
}

// requireDroppedByClose waits until the hold has decided every SyncStatus it was offered for the
// room's sockets (Service.HoldVerdicts, none still held), and fails the test unless it decided the
// last one, the answer to the row's failed frame, dropped by its socket's close. Where the hold
// releases that SyncStatus instead, the record says so whether or not the release beat the 4412
// close to the client.
func (r *storeHoldRig) requireDroppedByClose(t *testing.T) {
	t.Helper()
	verdicts := within(t, "the hold to decide every SyncStatus of the room's sockets", func() ([]HoldVerdict, bool) {
		verdicts, err := r.service.HoldVerdicts(r.artifactID)
		if err != nil {
			t.Fatalf("read the hold's verdicts: %v", err)
		}
		return verdicts, len(verdicts) > 0 && !slices.ContainsFunc(verdicts, func(verdict HoldVerdict) bool { return verdict.Verdict == HoldVerdictHeld })
	})
	if last := verdicts[len(verdicts)-1]; last.Verdict != HoldVerdictDroppedByClose {
		t.Fatalf("hold-verdicts records dropped by close: the hold decided the failed frame's SyncStatus %s (%+v)", last.Verdict, verdicts)
	}
}

// sendQuietly sends update on connection and drops a failed write: a socket the server has closed
// may refuse it, which a row about that close expects.
func sendQuietly(connection *gws.Conn, artifactID string, update []byte) {
	_ = connection.WriteMessage(gws.BinaryMessage, hocuspocusSyncMessage(artifactID, ygsync.EncodeUpdate(update)))
}

// The page's frames each row sends, read only by their bytes in doc_updates.
const (
	receiptParked      = "BYTES THE ROOM PARKS"
	receiptOtherParked = "OTHER BYTES THE ROOM PARKS"
	receiptParagraph   = "A PARAGRAPH THE ROOM INTEGRATES"
	receiptReadOnly    = "AN EDIT OF A READ-ONLY SOCKET"
)

func TestAReceiptFollowsTheStore(t *testing.T) {
	t.Parallel()

	// ygo's own wait (Server.AnswerOnceStored, which Dispatch sets) already holds a 1 until the
	// room's commits numbered by then are stored, so each row below whose frame commits nothing
	// runs a second time with ygo answering at once: the hold's own wait is then the one that keeps
	// the 1 back, and a hold that skipped the room's store would fail there.
	for _, answers := range receiptAnswerModes {
		t.Run("a reader that resends an edit the room has not stored gets no 1 until doc_updates holds it, "+answers.name, func(t *testing.T) {
			t.Parallel()
			rig := newStoreHoldRigWith(t, func(*Deps) {}, answers.serve)
			writer := rig.writerSocket(t)
			resender := rig.writerSocket(t)
			resent := watchAnswers(resender)
			rig.holdTheStore(t)
			edit := typedParagraph(t, heldEdit)
			sendUpdate(t, writer, rig.artifactID, edit)
			rig.roomHoldsUnstored(t, heldEdit)

			sendUpdate(t, resender, rig.artifactID, edit)
			resent.pingAnsweredFirst(t, resender, rig.artifactID, "the resending socket's Ping is answered while the edit it resent waits for the held store",
				"a reader that resends an edit the room holds gets no 1 until doc_updates holds it: the resend was answered 1 while the store was held")
			rig.releaseTheStore(t)
			if status := resent.awaitStatus(t, 1, "the resend's receipt once the store took the edit"); status != 1 {
				t.Fatalf("the resend was answered %d once the store took the edit, want 1", status)
			}
			rig.requireStored(t, heldEdit, "the resend was answered 1")
		})
	}

	t.Run("the writer's Ping is answered while its receipt waits for the held store", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		answers := watchAnswers(writer)
		rig.holdTheStore(t)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		answers.pingAnsweredFirst(t, writer, rig.artifactID, "the writer's Ping is answered while its receipt waits",
			"the writer's receipt came while the store was held: its edit was answered 1 before doc_updates held it")
		rig.releaseTheStore(t)
		if status := answers.awaitStatus(t, 1, "the writer's receipt once the store took its edit"); status != 1 {
			t.Fatalf("the writer's edit was answered %d once the store took it, want 1", status)
		}
		rig.requireStored(t, heldEdit, "the writer's edit was answered 1")
	})

	// A frame whose bytes park, with the room's appender held after it took them. INFRA-9179 R1,
	// R2 (LINUX-3245's parking kept): the bytes wait unjudged, so the frame is answered 0 and the
	// page keeps its row; #8370 answered it 1. The answer still waits for the store of the parked
	// bytes, as every SyncStatus does: the read loop that applied the frame has handed the append
	// off, so it reads the Ping while the append is held. The frame that lands the parked bytes, the
	// client's first insert, is answered 1, once doc_updates holds them landed.
	for _, mode := range parkedOnlyModes {
		t.Run("a frame whose bytes park is answered 0 only once they are in doc_updates, the frame that lands them 1, and its writer's Ping is answered meanwhile, "+mode.name, func(t *testing.T) {
			t.Parallel()
			rig := newStoreHoldRigWith(t, func(*Deps) {}, mode.serve)
			writer := rig.writerSocket(t)
			answers := watchAnswers(writer)
			rig.switches.Set(safedeletehooks.Settings{ParkedAppendPause: rig.artifactID})
			sendUpdate(t, writer, rig.artifactID, parkedOnlyEdit(8, receiptParked))
			rig.awaitParkedTaken(t, 1)
			rig.requireParked(t)
			answers.pingAnsweredFirst(t, writer, rig.artifactID, "the writer's Ping is answered while its parked append is held",
				"no 1 before the parked bytes are in doc_updates: the frame whose bytes park was answered 1 while their append was held")
			rig.requireNotStored(t, receiptParked, "while their append is held")

			rig.switches.Set(safedeletehooks.Settings{})
			if status := answers.awaitStatus(t, 1, "the answer of the frame whose bytes park"); status != 0 {
				t.Fatalf("the frame whose bytes park was answered %d, want 0: they wait unjudged, and the page deletes its row on a 1", status)
			}
			rig.requireStored(t, receiptParked, "the frame whose bytes park was answered before they were in doc_updates")
			sendUpdate(t, writer, rig.artifactID, parkedEditBase(8))
			if status := answers.awaitStatus(t, 2, "the receipt of the frame that lands the parked bytes"); status != 1 {
				t.Fatalf("the frame that lands the parked bytes was answered %d, want 1", status)
			}
			if markers := guardedMarkerCount(t, rig.database, rig.artifactID); markers != 0 {
				t.Fatalf("the frame that lands the parked bytes was answered 1 while doc_updates still marks %d guarded ranges: their landing was not stored", markers)
			}
		})
	}

	// A frame that deletes an item the room has not received parks its deletion as ordinary
	// parked bytes, which no judged apply guards, so its answer waits for the ordinary parked
	// entry (classifyDrained), not a guarded one. INFRA-9179 R1, R2: the deletion waits outside the
	// store, so the frame is answered 0; the frame of the item it deletes drains it, and is answered
	// 1.
	for _, mode := range parkedOnlyModes {
		t.Run("a frame whose deletion parks is answered 0 only once the deletion is in doc_updates, and the frame of the item it deletes 1, "+mode.name, func(t *testing.T) {
			t.Parallel()
			rig := newStoreHoldRigWith(t, func(*Deps) {}, mode.serve)
			writer := rig.writerSocket(t)
			answers := watchAnswers(writer)
			rig.switches.Set(safedeletehooks.Settings{ParkedAppendPause: rig.artifactID})
			sendUpdate(t, writer, rig.artifactID, parkedDeletion(9))
			rig.awaitParkedTaken(t, 1)
			if pending := rig.service.srv.GetDoc(rig.artifactID).PendingStats(); pending.DeleteRanges == 0 || pending.Guarded != 0 {
				t.Fatalf("the room parks %+v, want the deletion parked as ordinary bytes, so nothing here is tested", pending)
			}
			answers.pingAnsweredFirst(t, writer, rig.artifactID, "the writer's Ping is answered while its parked deletion's append is held",
				"no 1 before the parked deletion is in doc_updates: the frame whose deletion parks was answered 1 while its append was held")
			if held, err := rig.storeHoldsDeletionOf(9); err != nil || held {
				t.Fatalf("doc_updates holds the deletion (%v) while its append is held, so the row tests nothing", err)
			}
			rig.switches.Set(safedeletehooks.Settings{})
			if status := answers.awaitStatus(t, 1, "the answer of the frame whose deletion parks"); status != 0 {
				t.Fatalf("the frame whose deletion parks was answered %d, want 0: the deletion waits outside the store, and the page deletes its row on a 1", status)
			}
			if held, err := rig.storeHoldsDeletionOf(9); err != nil || !held {
				t.Fatalf("the frame whose deletion parks was answered, and doc_updates holds no deletion of client 9 (%v)", err)
			}
			sendUpdate(t, writer, rig.artifactID, parkedDeletionTarget(9))
			if status := answers.awaitStatus(t, 2, "the receipt of the frame of the deleted item"); status != 1 {
				t.Fatalf("the frame of the item the parked deletion deletes was answered %d, want 1", status)
			}
			if pending := rig.service.srv.GetDoc(rig.artifactID).PendingStats(); pending.DeleteRanges != 0 {
				t.Fatalf("the room still parks %+v once the deleted item arrived", pending)
			}
		})
	}

	// The room keeps one queue of parked bytes for all its sockets. Page A's apply queues its
	// bytes, and A's read loop is held before it hands them off, while page B's frame parks too and
	// B's hand-off starts the appender, which takes A's entry with B's. A's own hand-off then
	// starts nothing, and A's answer must still wait for A's bytes. INFRA-9179 R1, R2 (LINUX-3245's
	// parking kept): A's bytes wait unjudged, so that answer is 0, where #8370 answered 1.
	for _, mode := range parkedOnlyModes {
		t.Run("a frame whose bytes another socket's hand-off took gets no 1 before they are in doc_updates, "+mode.name, func(t *testing.T) {
			t.Parallel()
			rig := newStoreHoldRigWith(t, func(*Deps) {}, mode.serve)
			pageA := rig.writerSocket(t)
			answersA := watchAnswers(pageA)
			pageB := rig.writerSocket(t)
			inner := rig.service.srv.OnPeerUpdate
			paused, resume := make(chan struct{}), make(chan struct{})
			var pauseOnce, resumeOnce sync.Once
			resumeA := func() { resumeOnce.Do(func() { close(resume) }) }
			testcleanup.Add(t, resumeA)
			var pausing sync.Mutex
			armed := true
			rig.service.srv.OnPeerUpdate = func(info websocket.PeerUpdateInfo, apply func() error) error {
				return inner(info, func() error {
					err := apply()
					pausing.Lock()
					hold := armed && info.Room == rig.artifactID
					armed = false
					pausing.Unlock()
					if hold {
						pauseOnce.Do(func() { close(paused) })
						<-resume
					}
					return err
				})
			}
			rig.switches.Set(safedeletehooks.Settings{ParkedAppendPause: rig.artifactID})
			sendUpdate(t, pageA, rig.artifactID, parkedOnlyEdit(8, receiptParked))
			receiveWithin(t, "page A's hook to hold between its apply and its hand-off", paused)
			rig.requireParked(t)
			sendUpdate(t, pageB, rig.artifactID, parkedOnlyEdit(9, receiptOtherParked))
			rig.awaitParkedTaken(t, 2)
			resumeA()

			answersA.pingAnsweredFirst(t, pageA, rig.artifactID, "page A's Ping is answered while the appender B's hand-off started holds A's bytes",
				"A gets no 1 before its parked bytes are stored: page A was answered 1 while the appender held its bytes")
			rig.requireNotStored(t, receiptParked, "while the appender holds them")
			rig.switches.Set(safedeletehooks.Settings{})
			if status := answersA.awaitStatus(t, 1, "page A's answer"); status != 0 {
				t.Fatalf("page A was answered %d once its parked bytes were stored, want 0: they wait unjudged, and the page deletes its row on a 1", status)
			}
			rig.requireStored(t, receiptParked, "page A was answered before its parked bytes were stored")
		})
	}

	// Another drain of the room's log - a settlement's or a text read's exact read (readPoint) -
	// can take a frame's commit off the log between the frame's unlock and the room's observers.
	// The frame's own drain then finds the log empty and its hand-off finds nothing queued, so ygo
	// offers the frame's SyncStatus before the frame's parked entry is numbered. That SyncStatus
	// still waits until doc_updates holds the parked bytes, and an appender stores them. INFRA-9179
	// R1, R2 (LINUX-3245's parking kept): the bytes wait unjudged, so the SyncStatus is 0, where #8370
	// answered 1.
	for _, mode := range receiptAnswerModes {
		t.Run("a frame whose commit another drain classifies is answered 0 only once its parked bytes are in doc_updates, "+mode.name, func(t *testing.T) {
			t.Parallel()
			rig := newStoreHoldRigWith(t, func(deps *Deps) { deps.TestHooks = true }, mode.serve)
			writer := rig.writerSocket(t)
			answers := watchAnswers(writer)
			live := rig.service.srv.GetDoc(rig.artifactID)
			if live == nil {
				t.Fatal("the room is not resident")
			}
			// The frame's apply waits once it has committed, before the room's observers run.
			var mu sync.Mutex
			armed := false
			inApply, leaveApply := make(chan struct{}), make(chan struct{})
			var applyGone sync.Once
			letApplyGo := func() { applyGone.Do(func() { close(leaveApply) }) }
			testcleanup.Add(t, letApplyGo)
			live.SetApplyBudget(func(any) crdt.ApplyBudget {
				return crdt.ApplyBudget{
					Decoded: -1, Structs: -1, Bytes: -1, Split: -1,
					MayParkDeletes: func(crdt.ClientID) bool { return true },
					Integrated: func() {
						mu.Lock()
						hold := armed
						armed = false
						mu.Unlock()
						if hold {
							close(inApply)
							<-leaveApply
						}
					},
				}
			})
			// readPoint's drain waits once it has taken the frame's commit off the log, before it
			// classifies it. A page's bytes that wait for an edit the room lacks are guarded
			// (#8370's judged apply), so the drain is held for a commit that parked or guarded.
			inDrain, leaveDrain := make(chan struct{}), make(chan struct{})
			var drainHeld, drainGone sync.Once
			letDrainGo := func() { drainGone.Do(func() { close(leaveDrain) }) }
			testcleanup.Add(t, letDrainGo)
			delivered := func(room string, _ *roomCursor, _ uint64, logged crdt.LoggedUpdate, _ *commitNote) {
				if room == rig.artifactID && (len(logged.Parked) > 0 || len(logged.Guarded) > 0) {
					drainHeld.Do(func() { close(inDrain); <-leaveDrain })
				}
			}
			rig.service.commitHooks.afterClassDelivered.Store(&delivered)
			testcleanup.Add(t, func() { rig.service.commitHooks.afterClassDelivered.Store(nil) })
			mu.Lock()
			armed = true
			mu.Unlock()

			sendUpdate(t, writer, rig.artifactID, parkedOnlyEdit(8, receiptParked))
			receiveWithin(t, "the frame's apply to commit and wait before the room's observers", inApply)
			read := make(chan struct{})
			go func() {
				defer close(read)
				_, _, _, _ = rig.service.readPoint(rig.artifactID, live)
			}()
			receiveWithin(t, "readPoint's drain to take the frame's commit and wait before classifying it", inDrain)
			letApplyGo()
			// ygo has offered the frame's SyncStatus, which the hold holds until the commit is
			// classified.
			rig.awaitHeldVerdict(t)
			letDrainGo()
			receiveWithin(t, "readPoint to return", read)
			if status := answers.awaitStatus(t, 1, "the frame's answer"); status != 0 {
				t.Fatalf("the frame was answered %d once its parked bytes were stored, want 0: they wait unjudged, and the page deletes its row on a 1", status)
			}
			rig.requireStored(t, receiptParked, "the frame whose commit another drain classified was answered before its parked bytes were in doc_updates")
			within(t, "the room's queue of parked bytes to empty", func() (int, bool) {
				state := rig.service.lockExistingState(rig.artifactID)
				if state == nil {
					return 0, true
				}
				defer rig.service.unlockState(rig.artifactID, state)
				return len(state.parked), len(state.parked) == 0
			})
		})
	}

	// The read loop no longer stores the parked bytes, so ygo's Shutdown, which waits for the
	// read loops, no longer waits for their store: the service's own Shutdown does.
	t.Run("Shutdown returns only once doc_updates holds the parked bytes its appender held", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		rig.switches.Set(safedeletehooks.Settings{ParkedAppendPause: rig.artifactID})
		sendUpdate(t, writer, rig.artifactID, parkedOnlyEdit(8, receiptParked))
		rig.awaitParkedTaken(t, 1)

		outcome := make(chan string, 2)
		var waitingOnce sync.Once
		rig.service.awaitingParkedAppends = func() {
			waitingOnce.Do(func() { outcome <- "waiting for the parked appends" })
		}
		shutDown := make(chan error, 1)
		go func() {
			err := rig.service.Shutdown(context.Background())
			shutDown <- err
			outcome <- "returned"
		}()
		if reached := receiveWithin(t, "Shutdown to wait for the room's parked appends, or to return", outcome); reached == "returned" {
			rig.requireStored(t, receiptParked, "doc_updates holds the parked bytes after Shutdown")
		}
		rig.switches.Set(safedeletehooks.Settings{})
		if err := receiveWithin(t, "Shutdown to return once the appender is let go", shutDown); err != nil {
			t.Fatalf("shut the document service down: %v", err)
		}
		rig.requireStored(t, receiptParked, "doc_updates holds the parked bytes after Shutdown")
	})

	// A frame that only parks, whose append fails: the hold keeps its SyncStatus back, and the
	// room's close, with 4412, drops it unsent. With ygo answering at once, ygo offers that
	// SyncStatus as soon as the room applied the frame, so the hold alone keeps it back.
	// The appender waits until the hold holds that SyncStatus, so the failure comes after the offer.
	// The frame is answered 0 (INFRA-9179 R1, R2), so the row wants no SyncStatus of either value:
	// a hold that let the held answer go after the failure would send a 0, never a 1.
	for _, mode := range parkedOnlyModes {
		t.Run("a frame that only parks, whose append fails, gets no 1 and its socket is closed with 4412, "+mode.name, func(t *testing.T) {
			t.Parallel()
			rig := newStoreHoldRigWith(t, func(deps *Deps) { deps.TestHooks = true }, mode.serve)
			writer := rig.writerSocket(t)
			answers := watchAnswers(writer)
			rig.switches.Set(safedeletehooks.Settings{ParkedAppendPause: rig.artifactID, FailNextAppend: rig.artifactID})
			sendUpdate(t, writer, rig.artifactID, parkedOnlyEdit(8, receiptParked))
			rig.awaitParkedTaken(t, 1)
			rig.awaitHeldVerdict(t)
			// One setting lets the appender go and keeps its append failing.
			rig.switches.Set(safedeletehooks.Settings{FailNextAppend: rig.artifactID})
			answers.requireClosedWithNoAnswer(t, "the writing socket", contracts.DocumentAdmissionRevokedCloseCode)
			rig.requireDroppedByClose(t)
			rig.requireNotStored(t, receiptParked, "after their append failed")
		})
	}

	// A frame that integrates a paragraph and parks other bytes: ygo waits for the paragraph's
	// store, and the hold for the parked bytes'. INFRA-9179 R1, R2 (LINUX-3245's parking kept): the
	// parked bytes wait unjudged, so the frame is answered 0, where #8370 answered 1.
	t.Run("a frame that integrates and parks gets no SyncStatus before both parts are stored", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		answers := watchAnswers(writer)
		rig.switches.Set(safedeletehooks.Settings{ParkedAppendPause: rig.artifactID})
		sendUpdate(t, writer, rig.artifactID, rig.integratedAndParkedEdit(t, receiptParagraph, receiptParked))
		waitForPersistedProofTextHolding(t, rig.database, rig.artifactID, receiptParagraph)
		rig.awaitParkedTaken(t, 1)
		answers.pingAnsweredFirst(t, writer, rig.artifactID, "the writer's Ping is answered while the frame's parked append is held",
			"no SyncStatus before both parts are stored: the frame was answered 1 once its paragraph was stored and while its parked append was held")
		rig.requireNotStored(t, receiptParked, "while their append is held")
		rig.switches.Set(safedeletehooks.Settings{})
		if status := answers.awaitStatus(t, 1, "the frame's answer"); status != 0 {
			t.Fatalf("the frame was answered %d once both parts were stored, want 0: its parked bytes wait unjudged, and the page deletes its row on a 1", status)
		}
		rig.requireStored(t, receiptParked, "no SyncStatus before both parts are stored: the frame was answered")
	})

	// The frame is answered 0 (INFRA-9179 R1, R2), so the row wants no SyncStatus of either value
	// after its parked append fails, as the row above does.
	t.Run("a frame that integrates and parks, whose parked append fails, gets no 1 and its socket is closed with 4412", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRigWith(t, func(deps *Deps) { deps.TestHooks = true })
		writer := rig.writerSocket(t)
		answers := watchAnswers(writer)
		rig.switches.Set(safedeletehooks.Settings{ParkedAppendPause: rig.artifactID})
		sendUpdate(t, writer, rig.artifactID, rig.integratedAndParkedEdit(t, receiptParagraph, receiptParked))
		waitForPersistedProofTextHolding(t, rig.database, rig.artifactID, receiptParagraph)
		rig.awaitParkedTaken(t, 1)
		// ygo offers the frame's SyncStatus only once it has the paragraph's store report, which
		// can come after doc_updates holds the paragraph: the failure waits until the hold holds it.
		rig.awaitHeldVerdict(t)
		// One setting lets the appender go and fails its append: the room's next append, its
		// paragraph's being stored already.
		rig.switches.Set(safedeletehooks.Settings{FailNextAppend: rig.artifactID})
		answers.requireClosedWithNoAnswer(t, "the writing socket", contracts.DocumentAdmissionRevokedCloseCode)
		rig.requireDroppedByClose(t)
		rig.requireNotStored(t, receiptParked, "after their append failed")
	})

	// A settlement holds the document's lock while settlement_commit_pause holds it between its
	// repair and its commit, so both appends of the frame wait for that lock. Neither waits on the
	// read loop, which reads the Ping, and the answer follows once both are stored: 0, since the
	// parked bytes wait unjudged (INFRA-9179 R1, R2; LINUX-3245's parking kept), where #8370
	// answered 1.
	t.Run("a frame that integrates and parks while a settlement holds the document's lock does not deadlock its room", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		answers := watchAnswers(writer)
		// A block with no id is what the settlement's stamp gives one, the repair it holds.
		editLiveTree(t, rig.service, rig.artifactID, appendUnidentifiedBlocks(t, heldEdit))
		reached := make(chan struct{})
		var once sync.Once
		rig.service.beforeSettleCommit = func(room string) {
			if room == rig.artifactID {
				once.Do(func() { close(reached) })
			}
		}
		rig.switches.Set(safedeletehooks.Settings{SettlementCommitPause: rig.artifactID})
		settled := make(chan struct{})
		go func() {
			defer close(settled)
			settleNow(rig.service, rig.artifactID)
		}()
		receiveWithin(t, "the settlement to hold the document's lock before its commit", reached)

		sendUpdate(t, writer, rig.artifactID, rig.integratedAndParkedEdit(t, receiptParagraph, receiptParked))
		answers.pingAnsweredFirst(t, writer, rig.artifactID, "the writer's Ping is answered while a settlement holds the document's lock",
			"the SyncStatus follows the stores: the frame was answered 1 while a settlement held the lock both its appends take")
		rig.requireNotStored(t, receiptParagraph, "while the settlement holds the document's lock")
		rig.requireNotStored(t, receiptParked, "while the settlement holds the document's lock")
		rig.switches.Set(safedeletehooks.Settings{})
		receiveWithin(t, "the settlement to commit", settled)
		if status := answers.awaitStatus(t, 1, "the frame's answer once the settlement committed"); status != 0 {
			t.Fatalf("the frame was answered %d once the settlement let both its appends go, want 0: its parked bytes wait unjudged", status)
		}
		rig.requireStored(t, receiptParagraph, "the SyncStatus follows the stores: the frame was answered")
		rig.requireStored(t, receiptParked, "the SyncStatus follows the stores: the frame was answered")
	})

	// After the room's store fails, ygo answers each later frame of the room 0, and a resend of
	// the dropped edit is one; the hold keeps every SyncStatus of the failed instance back, and the
	// room's close is what the page learns of it: neither socket gets a SyncStatus of either value.
	t.Run("after a failed store a resend gets no 1 and its socket is closed with 4412", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		written := watchAnswers(writer)
		resender := rig.writerSocket(t)
		resent := watchAnswers(resender)
		instance := rig.awaitLiveInstance(t, nil)
		rig.switches.Set(safedeletehooks.Settings{FailNextAppend: rig.artifactID})
		edit := typedParagraph(t, heldEdit)
		sendUpdate(t, writer, rig.artifactID, edit)
		within(t, "the room instance to fail on its failed store", func() (string, bool) {
			failure := instance.deliveryFailure()
			return fmt.Sprintf("%v", failure), failure != nil
		})
		sendQuietly(resender, rig.artifactID, edit)
		resent.requireClosedWithNoAnswer(t, "the resending socket", contracts.DocumentAdmissionRevokedCloseCode)
		written.requireClosedWithNoAnswer(t, "the writing socket", contracts.DocumentAdmissionRevokedCloseCode)
	})

	// A read-only socket's Update is answered 0, and that 0 waits on the room's unstored edit as any
	// SyncStatus does, while the 1 answering its next frame, a SyncStep2, can be offered once the
	// store holds that edit: the 1 queues behind the held 0, so the page pairs each with its own
	// frame. The scheduling window that offers the 1 with no wait is short, so this row is positive
	// only; the order is the fork member's (y-send-hook's order test).
	t.Run("a read-only socket receives the 0 for its Update before the 1 for its SyncStep2", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		reader := rig.readOnlySocket(t)
		answers := watchAnswers(reader)
		rig.holdTheStore(t)
		sendUpdate(t, writer, rig.artifactID, typedParagraph(t, heldEdit))
		rig.roomHoldsUnstored(t, heldEdit)

		sendUpdate(t, reader, rig.artifactID, typedParagraph(t, receiptReadOnly))
		answers.pingAnsweredFirst(t, reader, rig.artifactID, "the read-only socket's Ping is answered while its 0 waits", "the read-only socket's Update was answered 1")
		rig.releaseTheStore(t)
		waitForPersistedProofTextHolding(t, rig.database, rig.artifactID, heldEdit)
		// A SyncStep2 carrying an update of nothing, which the room holds all of: ygo answers a
		// read-only socket's SyncStep2 1 when the room holds what it carries.
		emptyStep2 := encoding.EncodeBytes(func(encoder *encoding.Encoder) {
			encoder.WriteVarUint(ygsync.MsgSyncStep2)
			encoder.WriteVarBytes(emptyUpdateV1)
		})
		if err := reader.WriteMessage(gws.BinaryMessage, hocuspocusSyncMessage(rig.artifactID, emptyStep2)); err != nil {
			t.Fatalf("send the read-only socket's SyncStep2: %v", err)
		}
		answers.awaitStatus(t, 2, "the answers to the read-only socket's Update and SyncStep2")
		statuses := answers.statuses()
		if statuses[0].status != 0 || statuses[1].status != 1 {
			t.Fatalf("the socket receives the 0 before the 1: it received %d, then %d", statuses[0].status, statuses[1].status)
		}
		if path := os.Getenv(receiptPairingFixtureEnv); path != "" {
			writeReceiptPairingFixture(t, path, statuses[:2])
		}
	})

	// observer_delay_ms holds the room's update observer after the room applied edit E, so E is
	// not yet listed as unstored: a resend of E in that gap commits nothing, and its receipt still
	// waits for doc_updates to hold E.
	for _, answers := range receiptAnswerModes {
		t.Run("a resend of an edit whose observer has not run gets no receipt before doc_updates holds the edit, "+answers.name, func(t *testing.T) {
			t.Parallel()
			rig := newStoreHoldRigWith(t, func(*Deps) {}, answers.serve)
			writer := rig.writerSocket(t)
			resender := rig.writerSocket(t)
			resent := watchAnswers(resender)
			rig.switches.Set(safedeletehooks.Settings{ObserverDelayMS: 3000})
			edit := typedParagraph(t, heldEdit)
			sendUpdate(t, writer, rig.artifactID, edit)
			within(t, fmt.Sprintf("the room to hold %q before its observer lists it", heldEdit), func() (string, bool) {
				live := rig.service.srv.GetDoc(rig.artifactID)
				if live == nil {
					return "the room is not resident", false
				}
				return "the room does not hold it yet", bytes.Contains(crdt.EncodeStateAsUpdateV1(live, nil), []byte(heldEdit))
			})
			rig.requireNotStored(t, heldEdit, "while the room's observer has not run")

			sendUpdate(t, resender, rig.artifactID, edit)
			resent.pingAnsweredFirst(t, resender, rig.artifactID, "the resending socket's Ping is answered while the room's observer is held",
				"no receipt before doc_updates holds the edit: the resend was answered 1 while the room's observer had not run")
			rig.switches.Set(safedeletehooks.Settings{})
			if status := resent.awaitStatus(t, 1, "the resend's receipt"); status != 1 {
				t.Fatalf("the resend was answered %d once the edit was stored, want 1", status)
			}
			rig.requireStored(t, heldEdit, "no receipt before doc_updates holds the edit: the resend was answered 1")
		})
	}
}

// receiptAnswerModes are the two ways ygo answers a frame for the rows whose frame commits
// nothing: as Dispatch runs it, waiting itself for the room's numbered commits to be stored
// (Server.AnswerOnceStored), and answering at once, which leaves the hold's wait alone.
var receiptAnswerModes = []struct {
	name  string
	serve func(*websocket.Server)
}{
	{name: "with ygo's own wait", serve: func(*websocket.Server) {}},
	{name: "with ygo answering at once", serve: func(server *websocket.Server) { server.AnswerOnceStored = false }},
}

// parkedOnlyModes are the ways the rows whose frame only parks run: both of receiptAnswerModes.
// With ygo answering at once, ygo offers the frame's SyncStatus as 1 once the room applied it, so
// the hold alone keeps that 1 back until doc_updates holds the parked bytes.
var parkedOnlyModes = receiptAnswerModes

// receiptPairingFixture is the file the pairing row writes for the page's test: the SyncStatus
// messages, as hex, a read-only socket received for its Update and then its SyncStep2.
type receiptPairingFixture struct {
	About    string   `json:"about"`
	Received []string `json:"received"`
}

func writeReceiptPairingFixture(t *testing.T, path string, statuses []answerEvent) {
	t.Helper()
	fixture := receiptPairingFixture{
		About: "The SyncStatus messages a read-only document socket received from envoy-dispatch, in order: the answer to an Update it sent while the room held an edit the store did not hold yet, then the answer to the empty SyncStep2 it sent once the store held that edit. Written by " +
			"TestAReceiptFollowsTheStore (packages/envoy/internal/dispatch/docs/receipt_test.go) with " + receiptPairingFixtureEnv + " naming this file.",
	}
	for _, status := range statuses {
		fixture.Received = append(fixture.Received, hex.EncodeToString(status.message))
	}
	encoded, err := json.MarshalIndent(fixture, "", "  ")
	if err != nil {
		t.Fatalf("encode the pairing fixture: %v", err)
	}
	if err := os.WriteFile(path, append(encoded, '\n'), 0o644); err != nil {
		t.Fatalf("write the pairing fixture: %v", err)
	}
}
