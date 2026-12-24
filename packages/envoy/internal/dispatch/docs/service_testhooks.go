//go:build testhooks

package docs

import (
	"context"
	"sync/atomic"
)

// TestHooks is the switch of the document service's test hooks (Deps.TestHooks): Enabled builds
// the service with the hooks' state (newTestHooks), which every hook reads and steers. A service
// built without it holds none, and every hook answers ErrTestHooksOff. dispatchd-test's main turns
// it on; the production build's TestHooks is empty.
type TestHooks struct {
	Enabled bool
}

type quiesceState struct {
	on atomic.Bool
}

func (q *quiesceState) active() bool {
	return q.on.Load()
}

// Quiesce closes every live document room, flushing each through the store, and waits for the
// settlements already in flight to finish. Unlike Shutdown it leaves the service able to load
// rooms again, so the next document read starts from what the database now holds.
//
// Nothing in production calls it, and the production build does not declare it. It exists so the
// browser-test harness can truncate its database between scenarios with every document the
// previous scenario had open already written: a settlement still running would write to tables
// the truncate has just emptied, or wait on the truncate's locks and fail once it commits. The
// compaction queue is held for the same reason: it takes no note while Quiesce runs, Quiesce
// waits for a compaction already running and drops the documents the queue held, and the queue
// takes notes again once Quiesce returns.
func (s *Service) Quiesce(ctx context.Context) error {
	defer s.compactions.hold(ctx)()
	s.quiesce.on.Store(true)
	defer s.quiesce.on.Store(false)
	s.stopAllSettleTimers()
	var firstErr error
	s.rooms.Range(func(key, value any) bool {
		room := key.(string)
		state := value.(*roomState)
		state.mu.Lock()
		state.roomGeneration = s.nextRoomGeneration()
		s.stopSettleTimer(state.settle)
		state.settleFailures = 0
		state.lastActor = nil
		state.unsettled = false
		state.mu.Unlock()
		if err := s.evictRoom(ctx, room, state); err != nil && firstErr == nil {
			firstErr = err
		}
		return true
	})
	s.waitSettles(ctx)
	s.waitEvictions(ctx)
	s.rooms.Range(func(key, value any) bool {
		room := key.(string)
		state := value.(*roomState)
		state.mu.Lock()
		if !state.released && s.srv.GetDoc(room) == nil && state.settling == 0 && !s.isSettleTimerArmed(state.settle) {
			state.lastActor = nil
			state.unsettled = false
		}
		s.unlockState(room, state)
		return true
	})
	if err := ctx.Err(); err != nil {
		return err
	}
	return firstErr
}
