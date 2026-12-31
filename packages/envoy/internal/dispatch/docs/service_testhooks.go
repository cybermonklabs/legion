//go:build testhooks

package docs

import (
	"context"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
)

// TestHooks is the switch of the document service's test hooks (Deps.TestHooks). A service built
// with it off holds no hook state, and every hook answers ErrTestHooksOff.
type TestHooks bool

func (on TestHooks) state() *testHooks {
	if !on {
		return nil
	}
	return newTestHooks()
}

func (deps Deps) roomFaults() *roombus.Faults {
	if !deps.TestHooks {
		return nil
	}
	if err := CheckLegacyRoomChannels(deps.RoomFaults.DropLegacy); err != nil {
		panic(err)
	}
	faults, err := roombus.NewFaults(deps.RoomFaults)
	if err != nil {
		panic(err)
	}
	return faults
}

func (s *Service) parkCompactions(pg *PgVersioned) {
	if s.hooks != nil {
		pg.duringCompactionFold = s.parkCompaction
	}
}

type quiesceState struct {
	on atomic.Bool
}

func (q *quiesceState) active() bool {
	return q.on.Load()
}

func (s *Service) Quiesce(ctx context.Context) error {
	defer s.compactions.pause(ctx)()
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
		eviction := roomEvictionState{state: state, failedDone: state.failedDone}
		state.mu.Unlock()
		if err := s.evictRoom(ctx, room, eviction); err != nil && firstErr == nil {
			firstErr = err
		}
		return true
	})
	s.waitSettles(ctx)
	s.waitEvictions(ctx)
	s.rooms.Range(func(key, _ any) bool {
		s.releaseIfUnused(key.(string))
		return true
	})
	if err := ctx.Err(); err != nil {
		return err
	}
	return firstErr
}
