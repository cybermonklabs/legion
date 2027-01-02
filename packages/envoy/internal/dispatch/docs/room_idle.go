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

const keptAfterEdit = 30 * time.Minute

func (state *roomState) keptAtLocked(now time.Time) bool {
	return now.Before(state.keptUntil)
}

func (state *roomState) everKeptLocked() bool {
	return !state.keptUntil.IsZero()
}

func (s *Service) keepOpen(room string) {
	until := s.roomIdleClock.Now().Add(keptAfterEdit)
	if state := s.lockExistingState(room); state != nil {
		state.keptUntil = until
		s.unlockState(room, state)
	}
}

func (state *roomState) idleLocked() bool {
	return len(state.parked) == 0 && state.idleButForParkedLocked()
}

func (state *roomState) idleButForParkedLocked() bool {
	return state.settling == 0 && state.idleButForSavesLocked(nil)
}

func (state *roomState) idleForRebuildLocked(own *liveWrite) bool {
	return len(state.parked) == 0 && state.saving == 0 && state.idleButForSavesLocked(own)
}

func (state *roomState) idleButForSavesLocked(own *liveWrite) bool {
	return (state.liveWriter == nil || state.liveWriter == own) && state.retained == 0 && state.failed == nil &&
		len(state.connected) == 0 && state.admitting == 0 && state.pendingUpdates == 0 &&
		state.durableAppends.Load() == 0 && len(state.inflight) == 0 && !state.appendingParked && state.retiring == nil
}

func (s *Service) noteRoomUse(room string) {
	used := s.roomIdleClock.Now()
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	s.roomSlots.noteUseLocked(room, used)
}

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

func (s *Service) closeIdleRooms(now time.Time) {
	since := now.Add(-s.srv.RoomIdleTimeout)
	ctx := withRoomClose(poolguard.WithTransactionTracking(context.Background()))
	for _, room := range s.openRooms() {
		if s.stopping.Load() {
			return
		}
		s.dropUnusedTree(room, now)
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
	idle, parked := state.idleButForParkedLocked(), len(state.parked) > 0
	keeps, kept := state.keptAtLocked(now), state.everKeptLocked()
	s.unlockState(room, state)
	if !idle || s.srv.GetDoc(room) == nil {
		return
	}
	if parked {
		s.handOffParked(room)
		return
	}
	if keeps {
		return
	}
	_, err := s.retireRoom(ctx, room, func(state *roomState, _ *crdt.Doc) bool {
		return !state.keptAtLocked(now) && s.unusedSince(room, since)
	}, retireOptions{tryGate: true, leaveRows: kept})
	if err != nil && !errors.Is(err, websocket.ErrRoomNotFound) {
		s.log().Warn("dispatch: close a document that nothing uses; the next pass tries again", "room", room, "error", err)
	}
}
