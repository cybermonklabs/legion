package docs

import (
	"context"
	"errors"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"
)

func (s *Service) retireSettlementRoom(room string) {
	if s.stopping.Load() {
		return
	}
	defer s.closeOverLimit()
	state := s.lockExistingState(room)
	if state == nil {
		return
	}
	warmed := state.warmed
	switch {
	case warmed == nil:
	case s.loadEnded(warmed.load):
		state.warmed, warmed = nil, nil
	case s.srv.GetDoc(room) != warmed.doc:
		warmed = nil
	}
	unused := s.unusedLocked(state)
	s.unlockState(room, state)
	if warmed == nil || !unused {
		return
	}
	ctx := withSettlementLoad(withOwnerVerified(WithoutRecoveryWait(context.Background())))
	if _, err := s.retireRoom(ctx, room, func(state *roomState, held *crdt.Doc) bool {
		return state.warmed != nil && state.warmed.doc == held
	}); err != nil {
		s.log().Warn("dispatch: retire the room a settlement loaded; it stays until its idle minute runs out", "room", room, "error", err)
	}
}

// retireRoom closes room's open document when nothing uses it and may answers true for it. A save
// or a write that starts meanwhile waits for the close. It calls ygo's Apply, not roomServer's: a
// close that gives way must not start the next one.
func (s *Service) retireRoom(ctx context.Context, room string, may func(state *roomState, held *crdt.Doc) bool) (retired bool, err error) {
	var reserved *roomState
	var retireErr error
	err = s.srv.Server.Apply(ctx, room, func(held *crdt.Doc, _ func(func(*crdt.Transaction))) {
		if s.retireEntered != nil {
			s.retireEntered(room)
		}
		retired, retireErr = s.srv.retireInstance(ctx, room, held, func() bool {
			if reserved = s.reserveRetirement(room, held, may); reserved != nil && s.afterRetireReserved != nil {
				s.afterRetireReserved(room)
			}
			return reserved != nil
		})
	})
	if reserved != nil {
		if s.afterRetireLeft != nil {
			s.afterRetireLeft(room)
		}
		s.endRetirement(room, reserved)
	}
	if err == nil || errors.Is(err, websocket.ErrNoChanges) {
		err = retireErr
	}
	return retired, err
}

func (s *Service) reserveRetirement(room string, held *crdt.Doc, may func(state *roomState, held *crdt.Doc) bool) *roomState {
	for {
		state := s.lockExistingState(room)
		if state == nil {
			return nil
		}
		if retiring := state.retiring; retiring != nil {
			s.unlockState(room, state)
			_ = s.awaitRetirement(context.Background(), room, retiring)
			continue
		}
		if !may(state, held) || !s.unusedLocked(state) {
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
	return s.awaitEarlierWork(ctx, "the retirement of the document's room", retiring)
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
