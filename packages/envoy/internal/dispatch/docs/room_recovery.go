package docs

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Service) failRoom(room string, cause error) { s.failRoomOf(nil, room, cause) }

func (s *Service) failRoomOf(attempt *store.Attempt, room string, cause error) {
	state := s.lockState(room)
	defer s.unlockState(room, state)
	s.failRoomLockedOf(attempt, room, state, cause)
}

func (s *Service) failRoomLockedOf(attempt *store.Attempt, room string, state *roomState, cause error) {
	s.failRoomLocked(room, state, cause)
	if attempt == nil {
		return
	}
	done := state.failedDone
	attempt.AwaitRoom(store.RoomRecovery{
		ArtifactID: room, Generation: state.roomGeneration, FailedAt: state.failedAt,
	}, func(ctx context.Context) (time.Time, error) {
		select {
		case <-ctx.Done():
			return time.Time{}, ctx.Err()
		case <-done:
		}
		return time.Now(), s.roomFailure(room)
	})
}

func (s *Service) failRoomLocked(room string, state *roomState, cause error) {
	if state.failed != nil {
		return
	}
	s.log().Warn("dispatch: a document room failed", "room", room, "error", roomFailureClass(cause), roomFailureSQLState(cause))
	state.failed, state.failedAt = cause, time.Now()
	s.hooks.countRoomFailure(room)
	state.failedDone = make(chan struct{})
	done := state.failedDone
	eviction := roomEvictionState{state: state, failedDone: done}
	target := s.srv.LookupRoom(room)
	state.roomGeneration = s.nextRoomGeneration()
	s.stopSettleTimer(state.settle)
	failed := s.instanceOf(target.Doc())
	failed.failDelivery(cause)
	s.purgeSuppressedPersistence(room)
	state.shadow = nil
	tracked := s.admit(&s.evictions)
	go func() {
		if tracked {
			defer s.evictions.Done()
		}
		s.serviceSeams.runBeforeFailedEviction(room)
		s.hooks.awaitEvictionHold(room)
		frameCtx, cancel := context.WithTimeout(context.Background(), store.ServerTransactionBound)
		s.awaitCloseFrames(frameCtx, room, failed)
		cancel()
		err := s.retryRoomEviction(context.Background(), func(ctx context.Context) error {
			return s.evictFailed(ctx, room, eviction, target)
		})
		if err != nil {
			s.log().Warn("dispatch: a failed document room's eviction failed", "room", room, "error", err)
		}
		close(done)
	}()
}

func (s *Service) awaitRoomRecovery(ctx context.Context, room string) error {
	state := s.lockExistingState(room)
	if state == nil {
		return nil
	}
	failure := state.failed
	done := state.failedDone
	s.unlockState(room, state)
	if failure == nil {
		return nil
	}
	if ledgerFrom(ctx).inTransaction() {
		s.log().Warn("dispatch: refuse a transaction's operation on a failed document room",
			"room", room, "error", roomFailureClass(failure), roomFailureSQLState(failure))
		return fmt.Errorf("%w: %w", ErrServiceUnavailable, failure)
	}
	if ctx.Value(withoutRecoveryWait{}) != nil {
		return fmt.Errorf("%w: %w", ErrServiceUnavailable, failure)
	}
	s.serviceSeams.runAwaitingRecovery(room)
	select {
	case <-done:
		return s.roomFailure(room)
	case <-ctx.Done():
		return ctx.Err()
	}
}

type withoutRecoveryWait struct{}

func WithoutRecoveryWait(ctx context.Context) context.Context {
	return context.WithValue(ctx, withoutRecoveryWait{}, true)
}
