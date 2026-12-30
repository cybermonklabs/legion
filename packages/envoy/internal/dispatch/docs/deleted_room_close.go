package docs

import (
	"context"
	"errors"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"
)

func (s *Service) closeDeletedRoomSockets(ctx context.Context, room string, instance *roomInstance) {
	if instance == nil {
		return
	}
	instance.closeSocketsForDelete(s.safeDeleteHooks.EarlierPageClosedWith4410())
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
		for admission := range instance.delivery.sockets {
			if !admission.skipDeleteCount() {
				admission.closeFor(deletedRoomClose(admission, s.safeDeleteHooks.EarlierPageClosedWith4410()))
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

func (instance *roomInstance) closeSocketsForDelete(earlier4410 bool) {
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	instance.delivery.deleted, instance.delivery.deletedEarlier4410 = true, earlier4410
	for admission := range instance.delivery.sockets {
		instance.closeSocketLocked(admission)
	}
}

func (instance *roomInstance) failDeliveryForDelete(cause error, earlier4410 bool) {
	if instance == nil {
		return
	}
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	instance.failDeliveryLocked(cause)
	instance.delivery.deleted, instance.delivery.deletedEarlier4410 = true, earlier4410
}

func deletedRoomClose(admission *schemaAdmission, earlier4410 bool) deleteClose {
	return earlierPageClose(admission.earlierPage, earlier4410, "the document was deleted")
}
