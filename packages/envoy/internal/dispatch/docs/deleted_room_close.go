package docs

import (
	"context"
	"errors"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
)

func (s *Service) closeDeletedRoomSockets(ctx context.Context, room string, instance *roomInstance) {
	if instance == nil {
		return
	}
	instance.closeSocketsForDelete(s.safeDeleteHooks)
	s.awaitClosedSockets(ctx, room, instance)
}

func (s *Service) evictDeletedRoom(ctx context.Context, room string, live *crdt.Doc) error {
	return s.srv.closeWhenFree(ctx, room, func() error {
		target := s.srv.LookupRoom(room)
		if live == nil || target.Doc() != live {
			return nil
		}
		if err := s.refuseRoomClose(ctx, room); err != nil {
			return err
		}
		eviction, owned := s.invalidateForEviction(room, target)
		if !owned {
			return nil
		}
		err := s.srv.closeHeld(room, func() error { return target.Close(ctx, true) })
		if errors.Is(err, websocket.ErrRoomInUse) {
			return err
		}
		if err != nil && ctx.Err() != nil && s.srv.LookupRoom(room) != target {
			_ = s.forgetEvicted(room, eviction, nil)
			return err
		}
		return s.forgetEvicted(room, eviction, err)
	})
}

func (s *Service) keepOpenFlagSockets(instance *roomInstance) bool {
	if !s.safeDeleteHooks.CountCheckOpenFlagOnly() || instance == nil {
		return false
	}
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	if instance.delivery.deleted || instance.delivery.failure != nil || instance.cursor.droppedRefusal() {
		return false
	}
	keep := false
	for admission := range instance.delivery.sockets {
		if admission.skipDeleteCount() {
			keep = true
			break
		}
	}
	if keep {
		instance.delivery.beforeDeleteClose(s.safeDeleteHooks)
		for admission := range instance.delivery.sockets {
			if !admission.skipDeleteCount() {
				admission.closeFor(instance.delivery.afterDeleteCode(deletedRoomClose(admission)))
			}
		}
	}
	return keep
}

func (instance *roomInstance) markedDeleted() bool {
	if instance == nil {
		return false
	}
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	return instance.delivery.deleted
}

func (instance *roomInstance) closeSocketsForDelete(switches *safedeletehooks.Switches) {
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	instance.delivery.beforeDeleteClose(switches)
	instance.delivery.deleted = true
	for admission := range instance.delivery.sockets {
		instance.closeSocketLocked(admission)
	}
}

func (instance *roomInstance) failDeliveryForDelete(cause error, switches *safedeletehooks.Switches) {
	if instance == nil {
		return
	}
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	instance.failDeliveryLocked(cause)
	instance.delivery.beforeDeleteClose(switches)
	instance.delivery.deleted = true
}

func deletedRoomClose(admission *schemaAdmission) deleteClose {
	return earlierPageClose(admission.earlierPage, "the document was deleted")
}
