package docs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/contracts"
)

var errFailNextAppend = errors.New("the safe-delete switch fail_next_append failed this append")

func (s *Service) failNextAppend(room string) error {
	if s.safeDeleteHooks.FailNextAppend(room) {
		return errFailNextAppend
	}
	return nil
}

func (instance *roomInstance) queueParked(origin any) (uint64, *schemaAdmission) {
	if instance == nil {
		return 0, nil
	}
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	instance.delivery.parkedQueued++
	admission := instance.delivery.peers[origin]
	if admission != nil && admission.canWrite != nil {
		if instance.delivery.parkedChecks == nil {
			instance.delivery.parkedChecks = make(map[uint64]*schemaAdmission)
		}
		instance.delivery.parkedChecks[instance.delivery.parkedQueued] = admission
	}
	return instance.delivery.parkedQueued, admission
}

func (instance *roomInstance) storedParked(seq uint64) {
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	if seq == instance.delivery.parkedStored+1 {
		instance.delivery.parkedStored = seq
	}
	delete(instance.delivery.parkedChecks, seq)
	instance.delivery.stored.wake()
}

// WaitForParkedEdits returns once each browser edit that came before one it builds on is stored or
// dropped. A caller that must miss none first ends every socket that can bring another.
func (s *Service) WaitForParkedEdits() {
	s.parkedAppends.Wait()
}

func (s *Service) handOffParked(room string) {
	state := s.lockExistingState(room)
	if state == nil {
		return
	}
	start := len(state.parked) > 0 && !state.appendingParked
	if start {
		state.appendingParked = true
	}
	s.unlockState(room, state)
	if start {
		s.parkedAppends.Go(func() { s.appendParked(room, state) })
	}
}

func (s *Service) appendParked(room string, state *roomState) {
	for {
		state.mu.Lock()
		if state.released || len(state.parked) == 0 {
			state.appendingParked = false
			s.unlockState(room, state)
			s.closeOverLimit()
			return
		}
		batch := state.parked
		state.parked = nil
		state.mu.Unlock()
		s.safeDeleteHooks.AwaitParkedAppend(context.Background(), room)
		for _, entry := range batch {
			s.storeParkedEntry(room, entry)
			state.mu.Lock()
			state.parkedUnstored -= len(entry.update)
			state.mu.Unlock()
		}
	}
}

func (s *Service) storeParkedEntry(room string, entry parkedBytes) {
	if s.roomFailed(room) || entry.instance.cursor.droppedRefusal() {
		return
	}
	s.serviceSeams.runBeforeParkedAppend(room)
	err := s.failNextAppend(room)
	var version persistence.Version
	var cut [][2]uint64
	started := time.Now()
	if err == nil {
		ctx := withRoomCursor(context.Background(), &entry.instance.cursor)
		carried := &carriedEntry{admission: entry.admission, othersMeasured: entry.othersMeasured, credit: entry.credit}
		ctx = context.WithValue(ctx, parkedEntryKey{}, carried)
		if entry.guarded {
			version, cut, err = s.persistence.AppendGuardedUpdate(ctx, room, entry.update)
		} else {
			version, err = s.persistence.AppendParkedUpdate(ctx, room, entry.update)
		}
		*carried = carriedEntry{} // An idle connection keeps the context of its last statement.
	}
	if err != nil {
		s.appendFailed(room, entry.instance, started, fmt.Errorf("store the parked bytes of a document update: %w", err))
		return
	}
	if entry.instance.cursor.takeReplaced() {
		s.closeRoomOnReplacedHistory(room, entry.instance)
	}
	if len(cut) > 0 {
		s.refuseCutSender(entry, cut)
	} else if version == 0 {
		return
	}
	entry.instance.storedParked(entry.seq)
}

func (s *Service) refuseCutSender(entry parkedBytes, cut [][2]uint64) {
	for _, pair := range cut {
		s.refuseSuffix(entry.instance, crdt.ClientID(pair[0]), pair[1])
	}
	entry.instance.refuseSender(entry.admission)
	s.srv.ClosePeer(entry.origin, contracts.DocumentTooLargeCloseCode, contracts.DocumentUpdateRefusedCloseReason)
}
