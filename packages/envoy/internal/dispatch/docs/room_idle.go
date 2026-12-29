package docs

import (
	"context"
	"errors"
	"time"
	"weak"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/poolguard"
)

const (
	idlePassShortest = time.Second
	idlePassLongest  = 30 * time.Second
)

// keptAfterEdit is how long an agent's edit keeps its document open, for the agent that edits next.
const keptAfterEdit = 30 * time.Minute

func (state *roomState) keptAtLocked(now time.Time) bool {
	return now.Before(state.keptUntil)
}

func (s *Service) keepOpen(state *roomState) {
	until := s.roomIdleClock.Now().Add(keptAfterEdit)
	state.mu.Lock()
	defer state.mu.Unlock()
	state.keptUntil = until
}

// idleLocked answers whether nothing is inside the open document but own, the write that asks for
// its close; every other caller passes nil. A save that the document owes does not hold it: the
// stored row that owes it outlives the document, and a closed issue's document never pays it.
func (s *Service) idleLocked(state *roomState, own *liveWrite) bool {
	return len(state.parked) == 0 && s.idleButForParkedLocked(state, own)
}

func (s *Service) idleButForParkedLocked(state *roomState, own *liveWrite) bool {
	return (state.liveWriter == nil || state.liveWriter == own) && state.settling == 0 && state.failed == nil &&
		len(state.connected) == 0 && state.admitting == 0 && state.pendingUpdates == 0 &&
		state.durableAppends.Load() == 0 && len(state.inflight) == 0 && !state.appendingParked && state.retiring == nil
}

func (s *Service) noteRoomUse(room string) {
	used := s.roomIdleClock.Now()
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	s.roomSlots.noteUseLocked(room, used)
}

// noteUseLocked marks the newest load of room: an older one, whose document closed, can still be
// waiting for its unload.
func (slots *roomSlots) noteUseLocked(room string, used time.Time) {
	if loads := slots.rooms[room].loads; len(loads) > 0 {
		loads[len(loads)-1].used = used
	}
}

func (s *Service) unusedSince(room string, since time.Time) bool {
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	loads := s.roomSlots.rooms[room].loads
	return len(loads) > 0 && !loads[len(loads)-1].used.After(since)
}

// armIdlePassLocked arms the next pass where none is armed. The caller holds roomSlots.mu and has a
// document open. The timer holds the service weakly, so one that a test drops is still collected.
func (s *Service) armIdlePassLocked() {
	if s.roomSlots.idlePass != nil || s.stopping.Load() {
		return
	}
	owner := weak.Make(s)
	wait := min(max(s.srv.RoomIdleTimeout/2, idlePassShortest), idlePassLongest)
	s.roomSlots.idlePass = s.roomIdleClock.AfterFunc(wait, func() {
		if s := owner.Value(); s != nil {
			s.runIdlePass()
		}
	})
}

func (s *Service) runIdlePass() {
	if !s.admit(&s.evictions) {
		return
	}
	defer s.evictions.Done()
	s.closeIdleRooms(s.roomIdleClock.Now())
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	s.roomSlots.idlePass = nil
	for _, slot := range s.roomSlots.rooms {
		if len(slot.loads) > 0 {
			s.armIdlePassLocked()
			return
		}
	}
}

func (s *Service) stopIdlePass() {
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	if s.roomSlots.idlePass != nil {
		s.roomSlots.idlePass.Stop()
	}
}

// closeIdleRooms closes, as of now, each open document that nothing has used for the idle time and
// that no agent's edit keeps.
func (s *Service) closeIdleRooms(now time.Time) {
	since := now.Add(-s.srv.RoomIdleTimeout)
	ctx := withRoomClose(poolguard.WithTransactionTracking(context.Background()))
	for _, room := range s.openRooms() {
		if s.stopping.Load() {
			return
		}
		if s.unusedSince(room, since) {
			s.closeIdleRoom(ctx, room, now, since)
		}
	}
}

func (s *Service) closeIdleRoom(ctx context.Context, room string, now, since time.Time) {
	state := s.lockExistingState(room)
	if state == nil {
		return
	}
	idle, parked := s.idleButForParkedLocked(state, nil), len(state.parked) > 0
	keeps, kept := state.keptAtLocked(now), !state.keptUntil.IsZero()
	s.unlockState(room, state)
	// A document that still loads has no Doc yet, and asking to close it would wait for the load.
	if !idle || s.srv.GetDoc(room) == nil {
		return
	}
	if parked {
		// With no page left, no later update of one starts their store.
		s.handOffParked(room)
		return
	}
	if keeps {
		return
	}
	_, err := s.retireRoom(ctx, room, func(state *roomState, _ *crdt.Doc) bool {
		return s.idleLocked(state, nil) && !state.keptAtLocked(now) && s.unusedSince(room, since)
	}, retireOptions{tryGate: true, leaveRows: kept})
	if err != nil && !errors.Is(err, websocket.ErrRoomNotFound) {
		s.log().Warn("dispatch: close a document that nothing uses; the next pass tries again", "room", room, "error", err)
	}
}
