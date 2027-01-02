package docs

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/contracts"
)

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

func (instance *roomInstance) senderOf(origin any) *schemaAdmission {
	if instance == nil {
		return nil
	}
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	return instance.delivery.peers[origin]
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
	if entry.class != nil {
		adapter := &servicePersistenceAdapter{store: s.persistence, service: s}
		if stored, err := adapter.StoreUpdateStored(context.Background(), room, entry.class.update); err == nil && stored {
			entry.instance.storedParked(entry.seq)
		}
		return
	}
	err := s.safeDeleteHooks.BeforeAppend(room)
	var version persistence.Version
	var cut [][2]uint64
	started := time.Now()
	if err == nil {
		ctx := withRoomCursor(context.Background(), &entry.instance.cursor)
		carried := &carriedEntry{admission: entry.admission, othersMeasured: entry.othersMeasured, credit: entry.credit}
		ctx = context.WithValue(ctx, parkedEntryKey{}, carried)
		if entry.guarded {
			version, cut, err = s.persistence.AppendGuardedUpdate(ctx, room, entry.update, entry.message)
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
		s.refuseCutSender(room, entry.instance, entry.admission, entry.origin, entry.message, cut)
	} else if version == 0 {
		return
	}
	entry.instance.storedParked(entry.seq)
}

func (s *Service) refuseCutSenders(flush *RoomFlush) {
	cut := slices.DeleteFunc(slices.Clone(flush.classes), func(class *queuedClass) bool { return len(class.refusedCut) == 0 })
	if len(cut) == 0 || !s.admit(&s.refusals) {
		return
	}
	go func() {
		defer s.refusals.Done()
		for _, class := range cut {
			s.refuseCutSender(flush.room, class.instance, class.admission, class.origin, class.message, class.refusedCut)
		}
	}()
}

func (s *Service) refuseCutSender(room string, instance *roomInstance, admission *schemaAdmission, origin any, record *messageRecord, cut [][2]uint64) {
	rendering := s.renderingOf(s.srv.GetDoc(room))
	var stored <-chan error
	if rendering != nil {
		_, tooLarge, err := readRefusedSuffixes(context.Background(), s.store.Pool, room)
		if err != nil {
			s.log().Error("dispatch: read why another process refused a page's document update", "room", room, "error", LoggedFault(err))
		}
		rendering.noteRefusedForSize(tooLarge)
		items := make([]crdt.ID, len(cut))
		for index, pair := range cut {
			items[index] = crdt.ID{Client: crdt.ClientID(pair[0]), Clock: pair[1]}
		}
		message, rest := rendering.cutMessage(record, cut)
		if messages := rendering.refusedBy(items, message); len(messages) > 0 {
			stored = s.refuseMessages(room, rendering, messages,
				refusalDecision{items: items, cause: &refusedSuffixError{pairs: cut, tooLarge: rendering.refusedForSize(cut)}, rest: rest})
		}
	}
	for _, pair := range cut {
		instance.refuseSuffix(crdt.ClientID(pair[0]), pair[1])
	}
	instance.refuseSender(admission)
	if stored != nil && <-stored != nil {
		return
	}
	s.srv.ClosePeer(origin, contracts.DocumentTooLargeCloseCode, refusalReason(admission, rendering.refusedForSize(cut)))
}

func (r *roomRendering) cutMessage(record *messageRecord, cut [][2]uint64) (*waitingMessage, []guardedRange) {
	from := make(map[crdt.ClientID]uint64, len(cut))
	for _, pair := range cut {
		from[crdt.ClientID(pair[0])] = pair[1]
	}
	r.messages.mu.Lock()
	defer r.messages.mu.Unlock()
	for _, message := range r.messages.waiting {
		if message.record == record && record.refusedWhole(from, message.ranges) && len(withoutRanges(message.ranges, refusedRanges(from))) > 0 {
			return message, slices.Clone(message.ranges)
		}
	}
	return nil, nil
}
