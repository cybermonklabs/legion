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
	closes := warmed != nil && s.unusedLocked(state) && !state.keptAtLocked(s.roomIdleClock.Now())
	s.unlockState(room, state)
	if !closes {
		return
	}
	ctx := withSettlementLoad(withOwnerVerified(WithoutRecoveryWait(context.Background())))
	if _, err := s.retireRoom(ctx, room, func(state *roomState, held *crdt.Doc) bool {
		return state.warmed != nil && state.warmed.doc == held && s.unusedLocked(state) && !state.keptAtLocked(s.roomIdleClock.Now())
	}, retireOptions{}); err != nil {
		s.log().Warn("dispatch: retire the room a settlement loaded; it stays until its idle minute runs out", "room", room, "error", err)
	}
}

type retireOptions struct {
	// tryGate gives up where the document's gate is taken: a forced close can hold it until an append
	// gets the document's lock.
	tryGate bool
	// leaveRows closes the document without folding its stored rows, since what waits for the close
	// would wait for the fold too.
	leaveRows bool
}

type retirement struct {
	done      chan struct{}
	leaveRows bool
}

// retireRoom closes room's open document when may, asked with the document's record held, answers
// true for it. A save or a write that starts meanwhile waits for the close.
func (s *Service) retireRoom(ctx context.Context, room string, may func(state *roomState, held *crdt.Doc) bool, how retireOptions) (retired bool, err error) {
	var reserved *roomState
	var retireErr error
	// The embedded server's Apply, since a close that is declined must not count as a use.
	err = s.srv.Server.Apply(ctx, room, func(held *crdt.Doc, _ func(func(*crdt.Transaction))) {
		if s.retireEntered != nil {
			s.retireEntered(room)
		}
		var waitErr error
		retired, retireErr = s.srv.retireInstance(room, held, how.tryGate, func() bool {
			reserved, waitErr = s.reserveRetirement(ctx, room, held, may, how.leaveRows)
			if reserved != nil && s.afterRetireReserved != nil {
				s.afterRetireReserved(room)
			}
			return reserved != nil
		})
		retireErr = errors.Join(retireErr, waitErr)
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

func (s *Service) reserveRetirement(ctx context.Context, room string, held *crdt.Doc, may func(state *roomState, held *crdt.Doc) bool, leaveRows bool) (*roomState, error) {
	for {
		state := s.lockExistingState(room)
		if state == nil {
			return nil, nil
		}
		if retiring := state.retiring; retiring != nil {
			s.unlockState(room, state)
			if err := s.awaitRetirement(ctx, room, retiring); err != nil {
				return nil, err
			}
			continue
		}
		if !may(state, held) {
			s.unlockState(room, state)
			return nil, nil
		}
		state.retiring = &retirement{done: make(chan struct{}), leaveRows: leaveRows}
		s.unlockState(room, state)
		return state, nil
	}
}

func (s *Service) endRetirement(room string, state *roomState) {
	state.mu.Lock()
	retiring := state.retiring
	state.retiring = nil
	s.unlockState(room, state)
	close(retiring.done)
}

func (s *Service) awaitRetirement(ctx context.Context, room string, retiring *retirement) error {
	if s.awaitingRetirement != nil {
		s.awaitingRetirement(room)
	}
	select {
	case <-retiring.done:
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
