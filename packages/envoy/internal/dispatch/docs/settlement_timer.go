package docs

import (
	"time"
	"weak"

	"github.com/sjawhar/envoy/clock"
)

func (s *Service) scheduleSettle(room string) {
	s.scheduleSettleAfter(room, func(*roomState) {})
}

func (s *Service) scheduleSettleAfter(room string, prepareLocked func(state *roomState)) {
	if s.stopping.Load() || s.quiesce.active() || s.shuttingDown(room) {
		return
	}
	state := s.lockState(room)
	defer s.unlockState(room, state)
	prepareLocked(state)
	s.scheduleSettleLocked(room, state)
}

func (s *Service) scheduleSettleLocked(room string, state *roomState) {
	if state.unsettledSince.IsZero() {
		state.unsettledSince = s.clock.Now()
	}
	s.scheduleSettleAfterLocked(room, state, s.settlePauseLocked(room, state))
}

func (s *Service) scheduleSettleAfterLocked(room string, state *roomState, delay time.Duration) {
	if s.stopping.Load() || s.quiesce.active() || s.shuttingDown(room) || state.failed != nil {
		return
	}
	if state.liveWriter != nil {
		state.settleDeferred = true
		return
	}
	admitted := s.admit(&s.settles)
	if !admitted {
		return
	}
	state.raiseByEditLocked(s.nextRoomGeneration())
	generation := state.roomGeneration
	s.stopSettleTimer(state.settle)
	timerID := s.nextSettleTimer.Add(1)
	s.registerSettleTimer(timerID, room)
	owner, record := weak.Make(s), weak.Make(state)
	delay = max(delay, state.settleNext.Sub(s.clock.Now()))
	state.settleDue.arm(s.clock, delay)
	timer := s.clock.AfterFunc(delay, func() {
		s := owner.Value()
		if s == nil {
			return
		}
		defer s.settles.Done()
		defer func() {
			s.unregisterSettleTimer(timerID)
			s.releaseIfUnused(room)
			s.retireSettlementRoom(room)
		}()
		if s.stopping.Load() {
			return
		}
		leave, err := s.takeSettleLine(room)
		if err != nil {
			if s.serving.Err() == nil {
				s.log().Warn("dispatch: arm a document's settlement again, because its issue was not read", "room", room, "error", LoggedError(err))
				s.scheduleSettleAfter(room, s.pauseOwedTryLocked)
			}
			return
		}
		defer leave()
		state := record.Value()
		if current, _ := s.rooms.Load(room); state == nil || current != state {
			s.scheduleSettle(room)
			return
		}
		s.settleRoom(room, generation)
	})
	state.settle = timer
	s.attachSettleTimer(timerID, timer)
}

func (s *Service) settlePauseLocked(room string, state *roomState) time.Duration {
	if state.settling > 0 || s.settleLines.waits(room) {
		return s.settle
	}
	if !state.settleNext.IsZero() {
		return 0
	}
	return min(s.settle, max(0, s.latestSettle(state.unsettledSince).Sub(s.clock.Now())))
}

func (s *Service) latestSettle(unsettledSince time.Time) time.Time {
	return unsettledSince.Add(max(s.settlementLimits.unsettled, s.settle))
}

func (s *Service) owesTryLocked(state *roomState) bool {
	return s.owesTrySinceLocked(state, state.unsettledSince)
}

func (s *Service) owesTrySinceLocked(state *roomState, unsettledSince time.Time) bool {
	return !state.settleNext.IsZero() || !unsettledSince.IsZero() && !s.clock.Now().Before(s.latestSettle(unsettledSince))
}

func (s *Service) pauseOwedTryLocked(state *roomState) {
	if next := s.clock.Now().Add(s.settle); s.owesTryLocked(state) && state.settleNext.Before(next) {
		state.settleNext = next
	}
}

func (s *Service) startsLocked(state *roomState, generation uint64) bool {
	return state.roomGeneration == generation || s.owesTryLocked(state) && state.onlyEditsSinceLocked(generation)
}

func (st *settlement) overtakenLocked() bool {
	state := st.state
	return state.roomGeneration != st.generation && !(st.owesTryLocked() && state.onlyEditsSinceLocked(st.generation))
}

func (st *settlement) owesTryLocked() bool {
	since := st.unsettledSince
	if since.IsZero() {
		since = st.state.unsettledSince
	}
	return st.service.owesTrySinceLocked(st.state, since)
}

func (st *settlement) takeUnsettled() {
	st.state.mu.Lock()
	defer st.state.mu.Unlock()
	if st.unsettledSince.IsZero() {
		st.unsettledSince = st.state.unsettledSince
	}
	st.state.unsettledSince = time.Time{}
}

func (st *settlement) endTryLocked() {
	if !st.unsettledSince.IsZero() {
		st.state.unsettledSince = st.unsettledSince
	}
	st.service.pauseOwedTryLocked(st.state)
}

type settleTimer struct {
	room  string
	timer clock.Timer
}

func (s *Service) registerSettleTimer(timerID uint64, room string) {
	s.timerMu.Lock()
	s.timers[timerID] = settleTimer{room: room}
	s.timerMu.Unlock()
}

func (s *Service) attachSettleTimer(timerID uint64, timer clock.Timer) {
	s.timerMu.Lock()
	if armed, found := s.timers[timerID]; found {
		armed.timer = timer
		s.timers[timerID] = armed
	}
	s.timerMu.Unlock()
}

func (s *Service) unregisterSettleTimer(timerID uint64) {
	s.timerMu.Lock()
	delete(s.timers, timerID)
	s.timerMu.Unlock()
}

func (s *Service) stopSettleTimer(timer clock.Timer) bool {
	if !s.takeSettleTimer(timer) {
		return false
	}
	s.settles.Done()
	return true
}

func (s *Service) takeOverSettlementLocked(state *roomState) bool {
	stopped := s.stopSettleTimer(state.settle)
	return stopped || s.isSettleTimerArmed(state.settle) || state.settling > 0
}

func (s *Service) supersedeSettlementLocked(state *roomState) bool {
	state.roomGeneration = s.nextRoomGeneration()
	state.settleFailures = 0
	return s.takeOverSettlementLocked(state)
}

func (s *Service) takeSettleTimer(timer clock.Timer) bool {
	if timer == nil {
		return false
	}
	s.timerMu.Lock()
	defer s.timerMu.Unlock()
	for timerID, armed := range s.timers {
		if armed.timer != timer {
			continue
		}
		if !timer.Stop() {
			return false
		}
		delete(s.timers, timerID)
		return true
	}
	return false
}

func (s *Service) roomsDueToSettle() map[string]bool {
	s.timerMu.Lock()
	defer s.timerMu.Unlock()
	due := make(map[string]bool, len(s.timers))
	for _, armed := range s.timers {
		if !s.settleLines.waits(armed.room) {
			due[armed.room] = true
		}
	}
	return due
}

func (s *Service) stopAllSettleTimers() {
	s.timerMu.Lock()
	timers := make([]clock.Timer, 0, len(s.timers))
	for _, armed := range s.timers {
		if armed.timer != nil {
			timers = append(timers, armed.timer)
		}
	}
	s.timerMu.Unlock()
	for _, timer := range timers {
		s.stopSettleTimer(timer)
	}
}

func (s *Service) isSettleTimerArmed(timer clock.Timer) bool {
	if timer == nil {
		return false
	}
	s.timerMu.Lock()
	defer s.timerMu.Unlock()
	for _, armed := range s.timers {
		if armed.timer == timer {
			return true
		}
	}
	return false
}

func (s *Service) scheduleSettleAfterAppend(room string) {
	if s.stopping.Load() || s.shuttingDown(room) {
		return
	}
	state := s.lockState(room)
	defer s.unlockState(room, state)
	if s.isSettleTimerArmed(state.settle) {
		return
	}
	s.scheduleSettleLocked(room, state)
}

func (s *Service) rearmSettle(room string) {
	if s.stopping.Load() || s.shuttingDown(room) {
		return
	}
	state := s.lockExistingState(room)
	if state == nil {
		return
	}
	defer s.unlockState(room, state)
	if !s.isSettleTimerArmed(state.settle) && state.settling == 0 {
		return
	}
	s.scheduleSettleLocked(room, state)
}

func (s *Service) ScheduleSettlement(artifactID string) {
	s.scheduleSettle(artifactID)
}
