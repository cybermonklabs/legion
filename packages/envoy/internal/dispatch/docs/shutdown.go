package docs

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

const ShutdownDrainBudget = 9 * time.Second

// ShutdownReserve is the time that a stopping process gives Shutdown beyond ShutdownDrainBudget, to
// close its open documents.
const ShutdownReserve = 5 * time.Second

const (
	shutdownReleaseReserve = 2 * time.Second
	shutdownFlushReserve   = 500 * time.Millisecond
	shutdownReleaseLimit   = 5 * time.Second
	shutdownFlushLimit     = 2 * time.Second
)

func (s *Service) Shutdown(ctx context.Context) error {
	defer s.giveUpRooms(ctx)
	s.EndWaitsForSpace()
	drainClock := s.clock
	if !s.shutdownDrain.IsZero() {
		drainClock = clock.Real()
	}
	if end, bounded := ctx.Deadline(); bounded {
		var stop context.CancelFunc
		ctx, stop = drainClock.WithTimeout(ctx, time.Until(end)-shutdownReleaseReserve)
		defer stop()
	}
	s.compactions.shutDown()
	defer s.compactions.awaitStopped(ctx)
	type loadedRoom struct {
		name       string
		state      *roomState
		generation uint64
		connected  bool
		armed      bool
	}
	var loaded []loadedRoom
	s.rooms.Range(func(key, value any) bool {
		name := key.(string)
		state := value.(*roomState)
		s.shutdownRooms.Store(name, struct{}{})
		state.mu.Lock()
		state.retained++
		loaded = append(loaded, loadedRoom{
			name: name, state: state, generation: state.roomGeneration, connected: len(state.connected) > 0,
			armed: s.isSettleTimerArmed(state.settle) && !s.settleLines.waits(name),
		})
		state.mu.Unlock()
		return true
	})
	s.leave()
	s.stopAllSettleTimers()
	drainCtx, cancelDrain := s.shutdownDrain.WithTimeout(drainClock, ctx, ShutdownDrainBudget)
	defer cancelDrain()
	rooms := make([]string, 0, len(loaded))
	for _, room := range loaded {
		rooms = append(rooms, room.name)
	}
	rooms = s.serviceSeams.roomsSettledAtStop(rooms)
	owed := make(map[string]bool, len(rooms))
	var (
		mu       sync.Mutex
		drainErr error
		workers  duty.Work
	)
	for _, room := range loaded {
		workers.Go(func() {
			defer func() {
				room.state.mu.Lock()
				room.state.retained--
				s.unlockState(room.name, room.state)
			}()
			if err := s.waitForDurableAppends(drainCtx, room.name); err != nil {
				s.log().Warn("dispatch: stop document settlement before durable append drain", "room", room.name, "error", err)
				mu.Lock()
				drainErr = err
				mu.Unlock()
			} else {
				s.serviceSeams.settlementAtStop(func() {
					owes, err := settlementPending(drainCtx, s.store.Pool, room.name)
					if err != nil {
						s.log().Warn("dispatch: read whether the document owes a settlement before shutdown", "room", room.name, "error", err)
						owes = true
					} else {
						mu.Lock()
						owed[room.name] = owes
						mu.Unlock()
					}
					if owes {
						s.followUpSettlement(room.name, s.settleRoomWithin(drainCtx, room.name, room.generation, room.armed))
					}
				})()
			}
			if room.connected {
				if err := s.srv.closeRoom(ctx, room.name, true); err != nil && !errors.Is(err, websocket.ErrRoomNotFound) {
					s.log().Warn("dispatch: close document peers before shutdown", "room", room.name, "error", err)
				}
			}
		})
	}
	_ = workers.WaitContext(ctx)
	if err := ctx.Err(); err != nil {
		s.stopAccepting()
		mu.Lock()
		defer mu.Unlock()
		return settlementsUnconfirmed(err, owed, rooms)
	}
	s.waitSettles(drainCtx)
	s.stopAccepting()
	s.waitSettles(ctx)
	s.waitEvictions(ctx)
	_ = s.refusals.WaitContext(ctx)
	if err := ctx.Err(); err != nil {
		return settlementsUnconfirmed(err, owed, rooms)
	}
	s.reportShutdownSettlements(ctx, owed, rooms, drainCtx.Err() != nil)
	if drainErr != nil {
		return drainErr
	}
	err := s.srv.Shutdown(ctx)
	s.serviceSeams.runAwaitingParkedAppends()
	return errors.Join(err, s.parkedAppends.WaitContext(ctx))
}

func (s *Service) giveUpRooms(ctx context.Context) {
	limit := shutdownReleaseLimit
	if end, bounded := ctx.Deadline(); bounded {
		limit = min(limit, time.Until(end)-shutdownFlushReserve)
	}
	releasing, cancelRelease := context.WithTimeout(ctx, limit)
	defer cancelRelease()
	var closing duty.Work
	closing.Go(func() { _ = s.awarenessRelay.Close() })
	if s.store != nil {
		if err := s.roomOwners.ReleaseAll(releasing, s.store.Pool); err != nil {
			s.log().Warn("dispatch: give up the document rooms at shutdown", "error", err)
		}
	}
	s.compactions.awaitStopped(releasing)
	_ = closing.WaitContext(releasing)
	flushing, cancel := context.WithTimeout(ctx, shutdownFlushLimit)
	defer cancel()
	s.roomBus.Flush(flushing)
}

func (s *Service) roomsOwingSettlement(ctx context.Context, rooms []string) (map[string]bool, error) {
	pending := make(map[string]bool)
	if len(rooms) == 0 {
		return pending, nil
	}
	rows, err := s.store.Pool.Query(ctx, `
		select artifact_id::text from doc_settlements_pending where artifact_id::text = any($1)
	`, rooms)
	if err != nil {
		return nil, fmt.Errorf("read pending document settlements: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var room string
		if err := rows.Scan(&room); err != nil {
			return nil, fmt.Errorf("scan pending document settlement: %w", err)
		}
		pending[room] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read pending document settlements: %w", err)
	}
	return pending, nil
}

func (s *Service) reportShutdownSettlements(ctx context.Context, owed map[string]bool, rooms []string, budgetEnded bool) {
	left, err := s.roomsOwingSettlement(ctx, rooms)
	if err != nil {
		s.log().Warn("dispatch: read the documents left owing a settlement at shutdown", "error", err)
		return
	}
	for _, room := range rooms {
		switch {
		case left[room]:
			s.log().Warn("dispatch: document settlement left to resume after shutdown",
				"room", room, "shutdown_budget_ended", budgetEnded)
		case owed[room]:
			s.log().Info("dispatch: document settled before shutdown", "room", room)
		}
	}
}

func settlementsUnconfirmed(cause error, owed map[string]bool, rooms []string) error {
	named := make([]string, 0, len(rooms))
	for _, room := range rooms {
		if owes, read := owed[room]; !read || owes {
			named = append(named, room)
		}
	}
	if len(named) == 0 {
		return cause
	}
	sort.Strings(named)
	return fmt.Errorf("document settlement unconfirmed at shutdown for %s; one that did not commit resumes from its pending-settlement row: %w",
		strings.Join(named, ", "), cause)
}

func (s *Service) stopAccepting() {
	s.gateMu.Lock()
	if !s.stopping.Swap(true) && s.evictionRetriesDone != nil {
		close(s.evictionRetriesDone)
	}
	s.settles.Stop()
	s.evictions.Stop()
	s.refusals.Stop()
	s.busy.stop()
	s.gateMu.Unlock()
	s.stopIdlePass()
}

func (s *Service) admit(group *duty.Work) bool {
	s.gateMu.Lock()
	defer s.gateMu.Unlock()
	return group.Begin(1)
}

func (s *Service) waitSettles(ctx context.Context) {
	_ = s.settles.WaitContext(ctx)
}

func (s *Service) waitEvictions(ctx context.Context) {
	_ = s.evictions.WaitContext(ctx)
}

func (s *Service) shuttingDown(room string) bool {
	_, ok := s.shutdownRooms.Load(room)
	return ok
}
