package docs

import (
	"context"
	"errors"
	"time"
	"weak"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

const closeForRebuildWait = 250 * time.Millisecond

func (s *Service) closeForRebuild(ctx context.Context, q store.Queryer, room string, own *liveWrite) bool {
	ctx, cancel := context.WithTimeout(withRoomClose(ctx), closeForRebuildWait)
	defer cancel()
	for wait := time.Duration(0); ; {
		if !s.roomHeld(room) {
			return own == nil || own.cold
		}
		asked := s.roomIdleClock.Now()
		if s.refusesRebuild(room) || own == nil && s.personsTextOwed(ctx, q, room, asked) {
			return false
		}
		closed, err := s.retireRoom(ctx, room, func(state *roomState, _ *crdt.Doc) bool {
			return s.idleLocked(state, own) && !state.refusesRebuildLocked() && (own != nil || s.unusedSince(room, asked))
		}, retireOptions{tryGate: true, leaveRows: true})
		if closed {
			return true
		}
		if err != nil && ctx.Err() == nil && !errors.Is(err, websocket.ErrRoomNotFound) {
			s.log().Warn("dispatch: close a document for its rebuild", "room", room, "error", err)
		}
		wait = roomInUseBackoff.Next(wait)
		if clock.Real().Sleep(ctx, wait) != nil {
			return false
		}
	}
}

func (s *Service) refusesRebuild(room string) bool {
	if s.srv.GetDoc(room) == nil && s.roomHeld(room) {
		return true
	}
	state := s.lockExistingState(room)
	if state == nil {
		return false
	}
	defer s.unlockState(room, state)
	return state.refusesRebuildLocked()
}

func (state *roomState) refusesRebuildLocked() bool {
	return state.keptUntil.IsZero() || len(state.connected) > 0 || state.admitting > 0
}

func (s *Service) personsTextOwed(ctx context.Context, q store.Queryer, room string, now time.Time) bool {
	if s.unusedSince(room, now.Add(-s.srv.RoomIdleTimeout)) {
		return false
	}
	person, err := readLastPerson(ctx, q, room)
	if err != nil {
		s.log().Warn("dispatch: read whether a person's text waits for its save; the document stays open", "room", room, "error", err)
	}
	return err != nil || person != nil
}

func (s *Service) keepOpen(state *roomState) {
	until := s.roomIdleClock.Now().Add(keptAfterEdit)
	state.mu.Lock()
	defer state.mu.Unlock()
	state.keptUntil = until
}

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
		return s.idleLocked(state, nil) && !state.keptAtLocked(now) && s.unusedSince(room, since)
	}, retireOptions{tryGate: true, leaveRows: kept})
	if err != nil && !errors.Is(err, websocket.ErrRoomNotFound) {
		s.log().Warn("dispatch: close a document that nothing uses; the next pass tries again", "room", room, "error", err)
	}
}
