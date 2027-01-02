//go:build testhooks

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
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	"github.com/reearth/ygo/provider/websocket"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const receiptPairingFixtureEnv = "DISPATCH_CAPTURE_RECEIPT_PAIRING"

type answerEvent struct {
	pong    bool
	status  uint64
	message []byte
}

type answerWatch struct {
	mu     sync.Mutex
	events []answerEvent
	ended  error
}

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

func parkedOnlyEdit(client crdt.ClientID, text string) []byte {
	other := crdt.New(crdt.WithClientID(client))
	otherText := other.GetText(marksMapName)
	other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 0, "base", nil) })
	atBase := other.StateVector()
	other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 4, text, nil) })
	return crdt.EncodeStateAsUpdateV1(other, atBase)
}

func parkedEditBase(client crdt.ClientID) []byte {
	other := crdt.New(crdt.WithClientID(client))
	otherText := other.GetText(marksMapName)
	other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 0, "base", nil) })
	return crdt.EncodeStateAsUpdateV1(other, nil)
}

func parkedDeletion(client crdt.ClientID) []byte {
	other := crdt.New(crdt.WithClientID(client))
	otherText := other.GetText(marksMapName)
	other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 0, "gone", nil) })
	inserted := other.StateVector()
	other.Transact(func(txn *crdt.Transaction) { otherText.Delete(txn, 0, 4) })
	return crdt.EncodeStateAsUpdateV1(other, inserted)
}

func parkedDeletionTarget(client crdt.ClientID) []byte {
	other := crdt.New(crdt.WithClientID(client))
	otherText := other.GetText(marksMapName)
	other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 0, "gone", nil) })
	return crdt.EncodeStateAsUpdateV1(other, nil)
}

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

func (r *storeHoldRig) requireNotStored(t *testing.T, text, why string) {
	t.Helper()
	if held, err := r.storeHolds(text); err != nil || held {
		t.Fatalf("doc_updates holds %q (%v) %s, so the row tests nothing", text, err, why)
	}
}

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

func (r *storeHoldRig) readOnlySocket(t *testing.T) *gws.Conn {
	t.Helper()
	connection := mustDialPage(t, r.serverURL, r.artifactID, page(0, -1))
	if tokenWritable(t, connection, r.artifactID, "0") {
		t.Fatal("the room admitted a page of schema version 0 read-write")
	}
	return connection
}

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

func sendQuietly(connection *gws.Conn, artifactID string, update []byte) {
	_ = connection.WriteMessage(gws.BinaryMessage, hocuspocusSyncMessage(artifactID, ygsync.EncodeUpdate(update)))
}

const (
	receiptParked      = "BYTES THE ROOM PARKS"
	receiptOtherParked = "OTHER BYTES THE ROOM PARKS"
	receiptParagraph   = "A PARAGRAPH THE ROOM INTEGRATES"
	receiptReadOnly    = "AN EDIT OF A READ-ONLY SOCKET"
)

func (r *storeHoldRig) requireSchemaAdmissionForSyncReply(t *testing.T) {
	t.Helper()
	const text = "Paragraph carried in the sync reply."
	local := crdt.New()
	testcleanup.Add(t, local.Destroy)
	if err := crdt.ApplyUpdateV1(local, typedParagraph(t, text), nil); err != nil {
		t.Fatalf("put the unsent paragraph in the page: %v", err)
	}
	roomBefore := residentRoomMarkdown(t, r.service, r.artifactID)
	storedBefore := storedMarkdown(t, r.database, r.artifactID)
	headBefore := storedHead(t, r.database, r.artifactID)
	var replay []byte
	sendReply := func(t *testing.T, version int, wantScope string, wantStatus uint64) {
		t.Helper()
		socket := mustDialPage(t, r.serverURL, r.artifactID, page(version, pmdoc.SchemaCreatable()))
		first := readUntil(t, socket, hocuspocusSync).RemainingBytes()
		step2, err := ygsync.EncodeSyncStep2(local, first)
		if err != nil {
			t.Fatalf("encode the reply to the room's SyncStep1: %v", err)
		}
		if !bytes.Contains(step2, []byte(text)) {
			t.Fatal("the SyncStep2 reply did not carry the unsent paragraph")
		}
		if replay == nil {
			replay = step2
		} else if !bytes.Equal(step2, replay) {
			t.Fatal("the compatible page did not compute the same SyncStep2 as the stale page")
		}

		sendToken(t, socket, r.artifactID, strconv.Itoa(version))
		if answer := readTokenAnswer(t, socket); answer.scope != wantScope {
			t.Fatalf("the token was answered %s, want Authenticated %s", answer, wantScope)
		}
		if err := socket.WriteMessage(gws.BinaryMessage, hocuspocusSyncMessage(r.artifactID, replay)); err != nil {
			t.Fatalf("send the nonempty SyncStep2 after authentication: %v", err)
		}
		status, err := readUntil(t, socket, hocuspocusSyncStatus).ReadVarUint()
		if err != nil || status != wantStatus {
			t.Fatalf("authenticated %s page's SyncStep2 = SyncStatus %d (%v), want %d", wantScope, status, err, wantStatus)
		}
	}

	if !t.Run("stale", func(t *testing.T) {
		sendReply(t, 0, "readonly", 0)
		room := residentRoomMarkdown(t, r.service, r.artifactID)
		stored := storedMarkdown(t, r.database, r.artifactID)
		head := storedHead(t, r.database, r.artifactID)
		if room != roomBefore || stored != storedBefore || head != headBefore {
			t.Fatalf("stale page changed room %q -> %q or store %q -> %q (head %d -> %d)",
				roomBefore, room, storedBefore, stored, headBefore, head)
		}
	}) {
		return
	}
	t.Run("compatible", func(t *testing.T) {
		sendReply(t, pmdoc.SchemaVersion(), "read-write", 1)
		room := residentRoomMarkdown(t, r.service, r.artifactID)
		stored := storedMarkdown(t, r.database, r.artifactID)
		head := storedHead(t, r.database, r.artifactID)
		if !strings.Contains(room, text) || !strings.Contains(stored, text) || head <= headBefore {
			t.Fatalf("compatible page's paragraph did not reach the room and store: room %q, store %q, head %d -> %d", room, stored, headBefore, head)
		}
	})
}

func TestAReceiptFollowsTheStore(t *testing.T) {
	t.Parallel()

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
		drainToGiveUp(t, rig.service)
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
			rig.switches.Set(safedeletehooks.Settings{FailNextAppend: rig.artifactID})
			answers.requireClosedWithNoAnswer(t, "the writing socket", contracts.DocumentAdmissionRevokedCloseCode)
			rig.requireDroppedByClose(t)
			rig.requireNotStored(t, receiptParked, "after their append failed")
		})
	}

	t.Run("a frame that integrates and parks gets no SyncStatus before both parts are stored", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		answers := watchAnswers(writer)
		rig.holdTheStore(t)
		sendUpdate(t, writer, rig.artifactID, rig.integratedAndParkedEdit(t, receiptParagraph, receiptParked))
		rig.roomHoldsUnstored(t, receiptParagraph)
		rig.requireParked(t)
		answers.pingAnsweredFirst(t, writer, rig.artifactID, "the writer's Ping is answered while the append of the frame's two parts is held",
			"no SyncStatus before both parts are stored: the frame was answered while the append of its two parts was held")
		rig.requireNotStored(t, receiptParagraph, "while its append is held")
		rig.requireNotStored(t, receiptParked, "while their append is held")
		rig.releaseTheStore(t)
		if status := answers.awaitStatus(t, 1, "the frame's answer"); status != 0 {
			t.Fatalf("the frame was answered %d once both parts were stored, want 0: its parked bytes wait unjudged, and the page deletes its row on a 1", status)
		}
		rig.requireStored(t, receiptParagraph, "no SyncStatus before both parts are stored: the frame was answered")
		rig.requireStored(t, receiptParked, "no SyncStatus before both parts are stored: the frame was answered")
	})

	t.Run("a frame that integrates and parks, whose append fails, gets no 1, stores neither part and its socket is closed with 4412", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRigWith(t, func(deps *Deps) { deps.TestHooks = true })
		writer := rig.writerSocket(t)
		answers := watchAnswers(writer)
		if err := rig.service.HoldRoomPersistence(rig.artifactID, time.Hour); err != nil {
			t.Fatal(err)
		}
		testcleanup.Add(t, func() { rig.service.hooks.releasePersistenceHold(rig.artifactID) })
		sendUpdate(t, writer, rig.artifactID, rig.integratedAndParkedEdit(t, receiptParagraph, receiptParked))
		rig.roomHoldsUnstored(t, receiptParagraph)
		rig.requireParked(t)
		rig.awaitHeldVerdict(t)
		rig.switches.Set(safedeletehooks.Settings{FailNextAppend: rig.artifactID})
		rig.service.hooks.releasePersistenceHold(rig.artifactID)
		answers.requireClosedWithNoAnswer(t, "the writing socket", contracts.DocumentAdmissionRevokedCloseCode)
		rig.requireDroppedByClose(t)
		rig.requireNotStored(t, receiptParagraph, "after its append failed")
		rig.requireNotStored(t, receiptParked, "after their append failed")
	})

	t.Run("a writer's receipt follows the settlement that stores its edit", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRigWith(t, func(deps *Deps) { deps.TestHooks = true })
		room := rig.artifactID
		writer := rig.writerSocket(t)
		answers := watchAnswers(writer)
		instance := rig.awaitLiveInstance(t, nil)
		if err := rig.service.HoldRoomPersistence(room, time.Hour); err != nil {
			t.Fatalf("hold the writer's append: %v", err)
		}
		testcleanup.Add(t, func() { rig.service.hooks.releasePersistenceHold(room) })

		reached := make(chan struct{})
		var once sync.Once
		rig.service.beforeSettleCommit = func(settling string) {
			if settling == room {
				once.Do(func() { close(reached) })
			}
		}
		rig.switches.Set(safedeletehooks.Settings{SettlementCommitPause: room})
		sendUpdate(t, writer, room, typedParagraph(t, heldEdit))
		rig.roomHoldsUnstored(t, heldEdit)
		settled := make(chan struct{})
		go func() {
			defer close(settled)
			settleNow(rig.service, room)
		}()
		receiveWithin(t, "the settlement to stage the edit before committing", reached)
		if len(inFlightVersions(&instance.cursor)) == 0 {
			t.Fatal("the settlement staged no document update")
		}
		rig.requireNotStored(t, heldEdit, "before the settlement commits")
		rig.service.hooks.releasePersistenceHold(room)
		early := within(t, "the writer's append to wait behind the settlement or answer early", func() (bool, bool) {
			if len(answers.statuses()) > 0 {
				return true, true
			}
			return false, lockWaits(t, t.Context(), rig.database, "%pg_advisory_xact_lock(hashtext%") > 0
		})
		if early {
			t.Fatal("the writer got a receipt before its settlement committed")
		}
		answers.pingAnsweredFirst(t, writer, room, "the writer's Ping is answered while the settlement is held",
			"the writer got a receipt before its settlement committed")
		rig.requireNotStored(t, heldEdit, "while the settlement is still held")

		rig.switches.Set(safedeletehooks.Settings{})
		receiveWithin(t, "the settlement to commit", settled)
		if status := answers.awaitStatus(t, 1, "the writer's receipt once the settlement committed"); status != 1 {
			t.Fatalf("the writer got receipt %d after its settlement committed, want 1", status)
		}
		rig.requireStored(t, heldEdit, "after the writer's receipt")
	})

	t.Run("a frame that integrates and parks while a settlement holds the document's lock does not deadlock its room", func(t *testing.T) {
		t.Parallel()
		rig := newStoreHoldRig(t)
		writer := rig.writerSocket(t)
		answers := watchAnswers(writer)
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
		t.Run("schema admission for a nonempty SyncStep2", rig.requireSchemaAdmissionForSyncReply)
	})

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

var receiptAnswerModes = []struct {
	name  string
	serve func(*websocket.Server)
}{
	{name: "with ygo's own wait", serve: func(*websocket.Server) {}},
	{name: "with ygo answering at once", serve: func(server *websocket.Server) { server.AnswerOnceStored = false }},
}

var parkedOnlyModes = receiptAnswerModes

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
