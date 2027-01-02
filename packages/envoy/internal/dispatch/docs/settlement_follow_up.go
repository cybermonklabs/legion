package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
)

type settleNext int

const (
	settleEnded settleNext = iota
	settleRetry
	settleOutOfBudget
	settleRefusedInShutdown
	settleRoomFailed
	settleReloaded
	settleOvertaken
	settleStopped
	settleLater
)

type settleOutcome struct {
	next       settleNext
	err        error
	generation uint64
}

func (s *Service) settleRoom(room string, generation uint64) {
	s.followUpSettlement(room, s.settleRoomWithin(context.Background(), room, generation, false))
}

func (s *Service) followUpSettlement(room string, outcome settleOutcome) {
	switch outcome.next {
	case settleRetry:
		s.retrySettle(room, outcome.generation, outcome.err)
	case settleOutOfBudget:
		s.log().Warn("dispatch: document settlement stopped at the shutdown budget", "room", room, "error", outcome.err)
	case settleRefusedInShutdown:
		s.log().Warn("dispatch: skip shutdown document settlement that has to write into its room", "room", room, "error", outcome.err)
	case settleOvertaken:
		s.log().Info("dispatch: a document settlement was overtaken and stored no version; its next pass settles the document as it is then", "room", room, "error", outcome.err)
		s.settleAgain(room, outcome.generation)
	case settleStopped, settleLater:
		s.scheduleSettle(room)
	case settleEnded, settleRoomFailed, settleReloaded:
	}
}

func (s *Service) settleAgain(room string, generation uint64) {
	state := s.lockState(room)
	defer s.unlockState(room, state)
	s.pauseOwedTryLocked(state)
	if state.roomGeneration == generation {
		s.scheduleSettleLocked(room, state)
	}
}

func (s *Service) retrySettle(room string, generation uint64, err error) {
	state := s.lockState(room)
	defer s.unlockState(room, state)
	s.retrySettleLocked(room, state, generation, err)
}

func (s *Service) retrySettleLocked(room string, state *roomState, generation uint64, err error) {
	replaced := errors.Is(err, errRoomReplaced)
	if replaced {
		s.log().Info("dispatch: document settlement wrote nothing into a replaced room", "room", room, "error", err)
	} else {
		s.log().Error("dispatch: settle document", "room", room, "error", LoggedError(err))
	}
	s.pauseOwedTryLocked(state)
	if state.roomGeneration != generation {
		return
	}
	if !replaced && !errors.Is(err, doctext.ErrNoAnswer) {
		state.settleFailures++
		if state.settleFailures >= maxSettleFailures {
			s.failRoomLocked(room, state, fmt.Errorf("document settlement failed %d times: %w", state.settleFailures, err))
			return
		}
	}
	s.scheduleSettleLocked(room, state)
}
