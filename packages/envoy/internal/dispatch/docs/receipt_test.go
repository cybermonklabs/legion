package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/testwait"
)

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

func parkedDeletion(client crdt.ClientID) []byte {
	other := crdt.New(crdt.WithClientID(client))
	otherText := other.GetText("t")
	other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 0, "gone", nil) })
	inserted := other.StateVector()
	other.Transact(func(txn *crdt.Transaction) { otherText.Delete(txn, 0, 4) })
	return crdt.EncodeStateAsUpdateV1(other, inserted)
}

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

const (
	receiptParked      = "BYTES THE ROOM PARKS"
	receiptOtherParked = "OTHER BYTES THE ROOM PARKS"
	receiptParagraph   = "A PARAGRAPH THE ROOM INTEGRATES"
	receiptReadOnly    = "AN EDIT OF A READ-ONLY SOCKET"
)
