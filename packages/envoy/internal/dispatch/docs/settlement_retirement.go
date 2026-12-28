package docs

import (
	"context"
	"errors"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Service) retireSettlementRoom(room string) {
	if s.stopping.Load() {
		return
	}
	state := s.lockExistingState(room)
	if state == nil {
		return
	}
	warmed := state.warmed
	target := s.srv.LookupRoom(room)
	switch {
	case warmed == nil:
	case s.loadEnded(warmed.load):
		state.warmed, warmed = nil, nil
	case target.Doc() != warmed.doc:
		warmed = nil
	}
	unused := s.unusedLocked(state)
	s.unlockState(room, state)
	if warmed == nil || !unused {
		return
	}
	var reserved *roomState
	ctx, cancel := context.WithTimeout(context.Background(), store.ServerTransactionBound)
	defer cancel()
	err := s.withRoomCloseHold(ctx, room, target, func(held *websocket.RoomHold) error {
		if s.retireEntered != nil {
			s.retireEntered(room)
		}
		_, err := s.srv.retireInstance(ctx, room, target, held, func() bool {
			if reserved = s.reserveRetirement(ctx, room, target.Doc()); reserved != nil && s.afterRetireReserved != nil {
				s.afterRetireReserved(room)
			}
			return reserved != nil
		})
		return err
	})
	if reserved != nil {
		if s.afterRetireLeft != nil {
			s.afterRetireLeft(room)
		}
		s.endRetirement(room, reserved)
	}
	if errors.Is(err, websocket.ErrRoomNotFound) {
		return
	}
	if err != nil {
		s.log().Warn("dispatch: retire the room a settlement loaded; it stays until its idle minute runs out", "room", room, "error", err)
	}
}

func (s *Service) reserveRetirement(ctx context.Context, room string, held *crdt.Doc) *roomState {
	for {
		state := s.lockExistingState(room)
		if state == nil {
			return nil
		}
		if retiring := state.retiring; retiring != nil {
			s.unlockState(room, state)
			if err := s.awaitRetirement(ctx, room, retiring); err != nil {
				return nil
			}
			continue
		}
		if state.warmed == nil || state.warmed.doc != held || !s.unusedLocked(state) {
			s.unlockState(room, state)
			return nil
		}
		state.retiring = make(chan struct{})
		s.unlockState(room, state)
		return state
	}
}

func (s *Service) endRetirement(room string, state *roomState) {
	state.mu.Lock()
	retiring := state.retiring
	state.retiring = nil
	s.unlockState(room, state)
	close(retiring)
}

func (s *Service) awaitRetirement(ctx context.Context, room string, retiring <-chan struct{}) error {
	if s.awaitingRetirement != nil {
		s.awaitingRetirement(room)
	}
	select {
	case <-retiring:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) takeUpSettlementRoom(_ context.Context, room string) {
	if state := s.lockExistingState(room); state != nil {
		state.warmed = nil
		s.unlockState(room, state)
	}
}

type warmedRoom struct {
	doc  *crdt.Doc
	load *residentLoad
}
