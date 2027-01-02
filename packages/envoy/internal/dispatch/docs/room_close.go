package docs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomwork"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

func (s *Service) reloadReplacedRoom(ctx context.Context, room string, state *roomState, generation uint64, live *crdt.Doc, refusal error) {
	if s.shuttingDown(room) {
		s.log().Warn("dispatch: skip shutdown document settlement from a room whose stored history was replaced; the next process settles it",
			"room", room, "error", refusal)
		return
	}
	leftOpen := func(reason string) {
		s.log().Info("dispatch: left open a document room its settlement found on a replaced stored history",
			"room", room, "reason", reason, "error", refusal)
	}
	state.mu.Lock()
	if s.stopping.Load() || state.failed != nil {
		s.unlockState(room, state)
		return
	}
	if state.liveWriter != nil {
		state.settleDeferred = true
		s.unlockState(room, state)
		leftOpen("a live write of this process is open on it, and arms the settlement when it ends")
		return
	}
	if state.roomGeneration != generation {
		s.unlockState(room, state)
		leftOpen("the room's generation moved since the settlement read it, and what moved it settles the document")
		return
	}
	if state.pendingUpdates > 0 || state.durableAppends.Load() > 0 {
		s.scheduleSettleLocked(room, state)
		s.unlockState(room, state)
		leftOpen("an update of this room's has not been stored yet; the settlement is armed again")
		return
	}
	reservation, reserved := s.reserveRoomCloseLocked(room, state, live)
	s.unlockState(room, state)
	if !reserved {
		leftOpen("the room it read was retired, replaced or reserved by another close; the settlement is armed again")
		s.scheduleSettle(room)
		return
	}
	reservation.owesSettlement = true
	closed, err := s.closeReservedRoom(ctx, reservation)
	switch {
	case errors.Is(err, websocket.ErrRoomInUse):
		leftOpen("another caller is inside the room, which ygo closes no room under; the settlement is armed again")
	case err != nil:
		s.log().Warn("dispatch: close a document room its settlement found on a replaced stored history; the settlement is armed again",
			"room", room, "error", err)
	case closed:
		s.log().Info("dispatch: closed a document room its settlement found on a replaced stored history; settling it again from the store",
			"room", room, "error", refusal)
	default:
		leftOpen("the room it read was retired or replaced before the close reached it; the settlement is armed again")
	}
}

var errRoomCloseHeldOff = errors.New("the close of the room is held off")

func (s *Service) closeRoomBehindHead(ctx context.Context, room string, live *crdt.Doc) (closed bool, err error) {
	s.serviceSeams.runBeforeCloseBehindHeadLock(room)
	state := s.lockState(room)
	if state.failed != nil {
		s.unlockState(room, state)
		return false, nil
	}
	if state.openLiveWriteLocked() || (state.reloading && state.reservedFor != live) {
		s.unlockState(room, state)
		return false, errRoomCloseHeldOff
	}
	reservation, reserved := s.reserveRoomCloseLocked(room, state, live)
	s.unlockState(room, state)
	if !reserved {
		return false, nil
	}
	closed, err = s.closeReservedRoom(ctx, reservation)
	if err != nil && reservation.state.failure() != nil {
		return false, nil
	}
	if errors.Is(err, websocket.ErrRoomInUse) {
		return false, errRoomCloseHeldOff
	}
	return closed, err
}

type roomCloseReservation struct {
	room           string
	state          *roomState
	live           *crdt.Doc
	owesSettlement bool
}

func (s *Service) reserveRoomCloseLocked(room string, state *roomState, live *crdt.Doc) (roomCloseReservation, bool) {
	if state.reloading || state.released || state.failed != nil || s.srv.GetDoc(room) != live {
		return roomCloseReservation{}, false
	}
	state.reloading = true
	state.reservedFor = live
	state.roomGeneration = s.nextRoomGeneration()
	state.settleFailures = 0
	return roomCloseReservation{
		room:           room,
		state:          state,
		live:           live,
		owesSettlement: s.takeOverSettlementLocked(state),
	}, true
}

func (s *Service) closeReservedRoom(ctx context.Context, reservation roomCloseReservation) (closed bool, err error) {
	s.serviceSeams.runAfterRoomCloseReserved(reservation.room)
	closed, err = s.closeRoomInstance(ctx, reservation.room, reservation.live)
	s.serviceSeams.runAfterRoomClosed(reservation.room)
	state := reservation.state
	state.mu.Lock()
	if !state.released {
		state.reloading = false
	}
	state.reservedFor = nil
	s.unlockState(reservation.room, state)
	if reservation.owesSettlement {
		s.scheduleSettle(reservation.room)
	}
	return closed, err
}

func (s *Service) closeRoomInstance(ctx context.Context, room string, live *crdt.Doc) (closed bool, err error) {
	if s.srv.GetDoc(room) != live {
		return false, nil
	}
	var closeErr error
	err = s.srv.Apply(withOwnerVerified(WithoutRecoveryWait(ctx)), room, func(held *crdt.Doc, _ func(func(*crdt.Transaction))) {
		if held != live {
			return
		}
		s.serviceSeams.runAfterRoomClosePinned(room)
		closed, closeErr = s.srv.closeInstance(ctx, room, live)
	})
	if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		return false, err
	}
	return closed, closeErr
}

// missingRoomCloseTimeout bounds the close of a document that has no row, which holds no lock.
const missingRoomCloseTimeout = time.Minute

// deletedRoomClosePlaces is how many closes of one issue's deleted rooms stand in the order of this
// process's writes at once. That order is worked out again at each turn, over all that wait. With one
// place, the times that the closes give way to other writes would add up.
const deletedRoomClosePlaces = 8

// CloseDeletedRoom waits for a deleted document's room to be free only for as long as a background
// step may keep its locks. The reread of the stored rooms asks again for a room that it left. A close
// that has begun runs to its end and may outlive the document's lock. It closes only the room that it
// took.
func (s *Service) CloseDeletedRoom(ctx context.Context, artifactID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !s.roomHeld(artifactID) {
		return nil
	}
	return roomwork.Wait(ctx, func() error {
		leave, err := s.takeIssueLine(ctx, s.closeLines, artifactID)
		if err != nil {
			return err
		}
		defer leave()
		missing := true
		err = s.underDocumentLock(ctx, "deleted-room", artifactID, func(ctx context.Context, tx pgx.Tx, owner artifactOwner, _ bool) (documentWork, error) {
			missing = false
			if !owner.Removed && !owner.Retired {
				return documentDone, nil
			}
			if err := store.AllowIdle(ctx, tx, s.store.Pool.TurnLimits().Hold); err != nil {
				return documentLeft, err
			}
			if owner.Removed {
				s.closeDeletedRoomSockets(artifactID)
			}
			if err := s.Evict(ctx, artifactID); err != nil {
				return documentLeft, err
			}
			// There is nothing to store, and a close that outlived the session is done all the same.
			_ = tx.Rollback(ctx)
			return documentDone, nil
		})
		if err != nil || !missing {
			return err
		}
		return store.Within(ctx, s.log(), missingRoomCloseTimeout, "the room of a document without a row to be free", func(ctx context.Context) error {
			return s.Evict(ctx, artifactID)
		})
	})
}

func (s *Service) refuseClosedIssueAppend(room string, instance *roomInstance, started time.Time) {
	s.closeRefusedAppend(room, instance, appendCloseIssue, fmt.Errorf("%w: the document's issue is closed", errStoreDropped), started)
}

func (s *Service) refuseDeletedDocumentAppend(room string, instance *roomInstance) {
	s.closeRefusedAppend(room, instance, appendCloseDelete, fmt.Errorf("%w: the document is deleted", errStoreDropped), time.Time{})
}

const (
	appendCloseNone uint32 = iota
	appendCloseIssue
	appendCloseDelete
	appendCloseAccess
)

func (s *Service) closeRefusedAppend(room string, instance *roomInstance, refusal uint32, cause error, started time.Time) {
	if instance == nil && refusal == appendCloseAccess {
		return
	}
	if refusal == appendCloseDelete {
		instance.failDeliveryForDelete(cause, s.safeDeleteHooks)
	} else {
		instance.failDelivery(cause)
	}
	if instance != nil && !instance.refusedAppendClose.CompareAndSwap(appendCloseNone, refusal) {
		return
	}
	if refusal == appendCloseIssue {
		if !s.roomClosed(room) {
			s.log().Info("dispatch: closing a document room whose issue closed before this process heard of it", "room", room)
		}
	}
	tracked := s.admit(&s.evictions)
	go func() {
		if tracked {
			defer s.evictions.Done()
		}
		s.serviceSeams.runBeforeRefusedAppendClose(room, refusal)
		if instance == nil {
			ctx := poolguard.WithTransactionTracking(context.Background())
			if refusal == appendCloseIssue {
				s.closeRefusedAppendRoom(ctx, room, nil, started)
			} else {
				s.documentRemoved(ctx, room)
			}
			return
		}
		s.awaitCloseFrames(room, instance)
		if refusal == appendCloseIssue {
			s.closeRefusedAppendRoom(poolguard.WithTransactionTracking(context.Background()), room, instance, started)
		} else {
			s.evictRefusedInstance(room, instance)
		}
	}()
}

func (s *Service) dropOutlivedInstance(room string, instance *roomInstance, deletes int64) bool {
	if instance == nil || !instance.cursor.outlivedDelete(deletes) {
		return false
	}
	instance.cursor.dropRefused()
	s.refuseDeletedDocumentAppend(room, instance)
	return true
}

func (s *Service) evictRefusedInstance(room string, instance *roomInstance) {
	var state *roomState
	err := s.srv.closeOwned(room,
		func() bool {
			if s.instanceOf(s.srv.GetDoc(room)) != instance {
				return false
			}
			state = s.invalidateForEviction(room)
			return true
		},
		func(err error) error { return s.forgetEvicted(room, state, err) })
	if err != nil {
		s.log().Error("dispatch: close the editor room whose append was refused", "room", room, "error", err)
	}
}

func (s *Service) closeRefusedAppendRoom(ctx context.Context, room string, instance *roomInstance, started time.Time) {
	var change issueRoomChange
	record := sync.OnceFunc(func() {
		if state := s.lockExistingState(room); state != nil {
			change = s.recordIssueChangeLocked(state, issueRead{open: false, at: started})
			s.unlockState(room, state)
		}
	})
	if instance == nil {
		record()
		s.awaitSettlement(ctx, room)
	}
	owns := func(held *crdt.Doc) bool { return instance == nil || s.instanceOf(held) == instance }
	if err := s.closePinnedRoom(ctx, room, owns, record); err != nil && !errors.Is(err, websocket.ErrRoomNotFound) {
		s.log().Warn("dispatch: close a document room whose append was refused", "room", room, "error", err)
	}
	change.cancel()
	if change.owes {
		s.scheduleSettle(room)
	}
}

func (s *Service) closeRoomOnReplacedHistory(room string, instance *roomInstance) {
	admitted := s.admit(&s.evictions)
	if !admitted {
		return
	}
	go func() {
		defer s.evictions.Done()
		live := s.srv.GetDoc(room)
		if live == nil || s.instanceOf(live) != instance {
			return
		}
		if state := s.lockExistingState(room); state != nil {
			closing := state.closed
			s.unlockState(room, state)
			if closing {
				return
			}
		}
		ctx := poolguard.WithTransactionTracking(context.Background())
		closed, err := s.closeRoomBehindHead(ctx, room, live)
		for wait := time.Duration(0); errors.Is(err, errRoomCloseHeldOff) && !s.stopping.Load(); {
			wait = roomInUseBackoff.Next(wait)
			if err = clock.Real().Sleep(ctx, wait); err == nil {
				closed, err = s.closeRoomBehindHead(ctx, room, live)
			}
		}
		switch {
		case err != nil:
			if s.srv.GetDoc(room) == live {
				s.failRoom(room, fmt.Errorf("%w: room %s took a browser's update on a stored history replaced under it, and its close did not go through: %w",
					ErrRoomBehindHead, room, err))
			}
		case closed:
			s.log().Info("dispatch: closed a document room whose browser's update was stored on a history replaced under it", "room", room)
		}
	}()
}

func (s *Service) awaitSettlement(ctx context.Context, room string) {
	state := s.lockExistingState(room)
	if state == nil {
		return
	}
	settling := state.settling > 0
	s.unlockState(room, state)
	if !settling {
		return
	}
	err := s.waitRoomSettlement(ctx, room)
	if err != nil {
		s.log().Warn("dispatch: wait for a document's settlement before its room closes", "room", room, "error", err)
	}
}

func (s *Service) closePinnedRoom(ctx context.Context, room string, owns func(held *crdt.Doc) bool, beforeClose func()) error {
	return s.srv.closeWhenFree(ctx, room, func() error {
		var closeErr error
		err := s.srv.Apply(withRoomClose(ctx), room, func(held *crdt.Doc, _ func(func(*crdt.Transaction))) {
			if !owns(held) {
				return
			}
			s.serviceSeams.runAfterRoomClosePinned(room)
			beforeClose()
			_, closeErr = s.srv.closeWithin(room, held)
		})
		if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
			return err
		}
		if errors.Is(closeErr, websocket.ErrRoomInUse) && s.stopping.Load() {
			return ErrServiceUnavailable
		}
		return closeErr
	})
}

func (s *Service) Evict(ctx context.Context, artifactID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.evictRoom(ctx, artifactID, s.invalidateForEviction(artifactID))
}

func (s *Service) evictFailed(room string, state *roomState) error {
	return s.srv.closeOwned(room,
		func() bool {
			state.mu.Lock()
			defer state.mu.Unlock()
			return !state.released
		},
		func(err error) error { return s.forgetEvicted(room, state, err) })
}

func (s *Service) invalidateForEviction(room string) *roomState {
	state := s.lockExistingState(room)
	if state != nil {
		state.roomGeneration = s.nextRoomGeneration()
		state.settleFailures = 0
		s.stopSettleTimer(state.settle)
		s.unlockState(room, state)
	}
	return state
}

func (s *Service) evictRoom(ctx context.Context, room string, state *roomState) error {
	return s.forgetEvicted(room, state, s.srv.closeRoom(ctx, room, true))
}

func (s *Service) forgetEvicted(room string, state *roomState, err error) error {
	if err != nil && !errors.Is(err, websocket.ErrRoomNotFound) {
		return fmt.Errorf("evict live document: %w", err)
	}
	s.serviceSeams.runAfterRoomClosed(room)
	if state != nil {
		state.mu.Lock()
		if !state.released {
			if state.failed != nil {
				s.handOverFailedRoomLocked(room, state)
			} else {
				s.releaseIfUnusedLocked(room, state)
			}
		}
		state.mu.Unlock()
	}
	return nil
}
