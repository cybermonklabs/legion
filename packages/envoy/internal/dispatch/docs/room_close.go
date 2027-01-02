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
	"github.com/sjawhar/envoy/internal/dispatch/retry"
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
	closeCtx, cancel := context.WithTimeout(ctx, store.ServerTransactionBound)
	defer cancel()
	closed, err = s.closeReservedRoom(closeCtx, reservation)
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

func (s *Service) refuseRoomClose(ctx context.Context, room string) error {
	if err := s.refuseUnavailableRoom(ctx, room); err != nil {
		return err
	}
	return s.roomFailure(room)
}

func (s *Service) withRoomCloseHold(ctx context.Context, room string, target websocket.RoomHandle, close func(*websocket.RoomHold) error) error {
	if err := s.refuseRoomClose(ctx, room); err != nil {
		return err
	}
	return target.WithHold(ctx, close)
}

func (s *Service) closeRoomInstance(ctx context.Context, room string, live *crdt.Doc) (closed bool, err error) {
	target := s.srv.LookupRoom(room)
	if live == nil || target.Doc() != live {
		return false, nil
	}
	err = s.withRoomCloseHold(ctx, room, target, func(held *websocket.RoomHold) error {
		s.serviceSeams.runAfterRoomClosePinned(room)
		var err error
		closed, err = s.srv.closeInstance(ctx, room, target, held)
		return err
	})
	if errors.Is(err, websocket.ErrRoomNotFound) {
		return false, nil
	}
	return closed, err
}

// CloseDeletedRoom rechecks removal or retirement under the owner lock and closes only the room
// that it finds live there. A room whose instance a cut close marked is evicted after a restore.
func (s *Service) CloseDeletedRoom(ctx context.Context, artifactID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !s.roomHeld(artifactID) {
		return nil
	}
	var owner artifactOwner
	var missing bool
	return s.roomReread.locks.underLock(ctx, "the close of a deleted document's room", func(tx pgx.Tx) error {
		var err error
		owner, _, err = lockArtifactOwner(ctx, tx, artifactID)
		missing = errors.Is(err, pgx.ErrNoRows)
		if missing {
			return nil
		}
		return err
	}, func(ctx context.Context, _ pgx.Tx) error {
		live := s.srv.GetDoc(artifactID)
		if live == nil {
			return nil
		}
		instance := s.instanceOf(live)
		stands := !missing && !owner.Removed && !owner.Retired
		if stands && !instance.markedDeleted() {
			return nil
		}
		if !stands && !missing && owner.Removed {
			if !owner.Retired && s.keepOpenFlagSockets(instance) {
				return nil
			}
			s.closeDeletedRoomSockets(ctx, artifactID, instance)
		}
		return s.evictDeletedRoom(ctx, artifactID, live)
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
	var target websocket.RoomHandle
	if instance != nil {
		if refusal == appendCloseDelete {
			instance.failDeliveryForDelete(cause, s.safeDeleteHooks)
		} else {
			instance.failDelivery(cause)
		}
		if !instance.refusedAppendClose.CompareAndSwap(appendCloseNone, refusal) {
			return
		}
		target = s.srv.LookupRoom(room)
		if live := target.Doc(); live == nil || s.instanceOf(live) != instance {
			return
		}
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
		ctx := poolguard.WithTransactionTracking(context.Background())
		if instance == nil {
			if refusal == appendCloseIssue {
				s.closeRefusedAppendRoom(ctx, room, nil, started)
			} else {
				s.documentRemoved(ctx, room)
			}
			return
		}
		frameCtx, cancel := context.WithTimeout(ctx, store.ServerTransactionBound)
		s.awaitCloseFrames(frameCtx, room, instance)
		cancel()
		if refusal == appendCloseIssue {
			s.closeRefusedAppendRoom(ctx, room, instance, started)
		} else {
			s.evictRefusedInstance(ctx, room, target)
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

func (s *Service) evictRefusedInstance(ctx context.Context, room string, target websocket.RoomHandle) {
	err := s.retryRoomEviction(ctx, func(attempt context.Context) error {
		var eviction roomEvictionState
		return s.srv.closeOwned(attempt, room, target, func() bool {
			var owned bool
			eviction, owned = s.invalidateForEviction(room, target)
			return owned
		}, func(err error) error { return s.forgetEvicted(room, eviction, err) })
	})
	if err != nil {
		s.log().Error("dispatch: close the editor room whose append was refused", "room", room, "error", err)
		return
	}
	if s.srv.LookupRoom(room) == target {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, store.ServerTransactionBound)
	defer cancel()
	var owed bool
	if err := s.queryFrom(ctx).QueryRow(ctx, `
		select exists (
			select from doc_settlements_pending p
			where p.artifact_id = $1
				and not exists (
					select from artifact_deletions d where d.artifact_id = p.artifact_id and d.deleted_at is not null
				)
				and not exists (
					select from artifact_retirements r where r.artifact_id = p.artifact_id
				)
		)
	`, room).Scan(&owed); err != nil {
		s.log().Error("dispatch: read whether the refused editor room still owes a settlement", "room", room, "error", err)
		return
	}
	if owed {
		s.scheduleSettle(room)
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
		if err := s.awaitSettlement(ctx, room); err != nil {
			s.log().Warn("dispatch: wait for a document's settlement before its room closes", "room", room, "error", err)
		}
	}
	owns := func(held *crdt.Doc) bool { return instance == nil || s.instanceOf(held) == instance }
	err := s.retryRoomEviction(ctx, func(attempt context.Context) error {
		return s.closePinnedRoom(attempt, room, owns, record)
	})
	if err != nil && !errors.Is(err, websocket.ErrRoomNotFound) {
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

func (s *Service) awaitSettlement(ctx context.Context, room string) error {
	state := s.lockExistingState(room)
	if state == nil {
		return nil
	}
	settling := state.settling > 0
	s.unlockState(room, state)
	if !settling {
		return nil
	}
	return s.waitRoomSettlement(ctx, room)
}

func (s *Service) closePinnedRoom(ctx context.Context, room string, owns func(held *crdt.Doc) bool, beforeClose func()) error {
	return s.srv.closeWhenFree(ctx, room, func() error {
		s.serviceSeams.runBeforeRoomClosePin(room)
		target := s.srv.LookupRoom(room)
		if target == (websocket.RoomHandle{}) {
			return websocket.ErrRoomNotFound
		}
		err := target.WithHold(ctx, func(held *websocket.RoomHold) error {
			doc := target.Doc()
			if doc == nil || !owns(doc) {
				return nil
			}
			s.serviceSeams.runAfterRoomClosePinned(room)
			if s.srv.LookupRoom(room) != target {
				return nil
			}
			beforeClose()
			closed, err := s.srv.closeWithin(ctx, room, target, held)
			if closed {
				return nil
			}
			return err
		})
		if errors.Is(err, websocket.ErrRoomInUse) && s.stopping.Load() {
			return ErrServiceUnavailable
		}
		return err
	})
}

func (s *Service) Evict(ctx context.Context, artifactID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	eviction, _ := s.invalidateForEviction(artifactID, websocket.RoomHandle{})
	return s.evictRoom(ctx, artifactID, eviction)
}

func (s *Service) evictFailed(ctx context.Context, room string, eviction roomEvictionState, target websocket.RoomHandle) error {
	ownsFailure := func() bool {
		eviction.state.mu.Lock()
		defer eviction.state.mu.Unlock()
		return !eviction.state.released && eviction.ownsFailureLocked()
	}
	gone := func() bool {
		return target == (websocket.RoomHandle{}) || s.srv.LookupRoom(room) != target
	}
	if gone() {
		if !ownsFailure() {
			return nil
		}
		return s.forgetEvicted(room, eviction, nil)
	}
	err := s.srv.closeOwned(ctx, room, target, ownsFailure,
		func(err error) error { return s.forgetEvicted(room, eviction, err) })
	if err != nil && gone() && ownsFailure() {
		return s.forgetEvicted(room, eviction, nil)
	}
	return err
}

var removedRoomBackoff = retry.Backoff{Base: time.Second, Cap: 30 * time.Second}

func (s *Service) retryRoomEviction(ctx context.Context, close func(context.Context) error) error {
	var delay time.Duration
	for {
		attempt, cancel := context.WithTimeout(ctx, store.ServerTransactionBound)
		err := close(attempt)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || s.stopping.Load() || ctx.Err() != nil {
			return err
		}
		delay = removedRoomBackoff.Next(delay)
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
			if s.stopping.Load() {
				return err
			}
		case <-s.evictionRetriesDone:
			timer.Stop()
			return err
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
	}
}

type roomEvictionState struct {
	state      *roomState
	failedDone <-chan struct{}
}

func (e roomEvictionState) ownsFailureLocked() bool {
	return e.failedDone != nil && e.state.failed != nil && e.state.failedDone == e.failedDone
}

func (s *Service) invalidateForEviction(room string, expected websocket.RoomHandle) (roomEvictionState, bool) {
	state := s.lockExistingState(room)
	if state != nil {
		defer s.unlockState(room, state)
	}
	if expected != (websocket.RoomHandle{}) && s.srv.LookupRoom(room) != expected {
		return roomEvictionState{}, false
	}
	if state == nil {
		return roomEvictionState{}, true
	}
	state.roomGeneration = s.nextRoomGeneration()
	state.settleFailures = 0
	s.stopSettleTimer(state.settle)
	return roomEvictionState{state: state, failedDone: state.failedDone}, true
}

func (s *Service) evictRoom(ctx context.Context, room string, eviction roomEvictionState) error {
	return s.forgetEvicted(room, eviction, s.srv.closeRoom(ctx, room, true))
}

func (s *Service) forgetEvicted(room string, eviction roomEvictionState, err error) error {
	if err != nil && !errors.Is(err, websocket.ErrRoomNotFound) {
		return fmt.Errorf("evict live document: %w", err)
	}
	s.serviceSeams.runAfterRoomClosed(room)
	if state := eviction.state; state != nil {
		state.mu.Lock()
		if !state.released {
			if eviction.ownsFailureLocked() {
				s.handOverFailedRoomLocked(room, state)
			} else {
				s.releaseIfUnusedLocked(room, state)
			}
		}
		state.mu.Unlock()
	}
	return nil
}
