package docs

import (
	"context"

	"github.com/reearth/ygo/crdt"
)

func staleRoom(instance *roomInstance, deletes int64) bool {
	return instance != nil && (instance.cursor.outlivedDelete(deletes) || instance.cursor.droppedRefusal())
}

func (s *Service) closeStaleRoom(room string, instance *roomInstance, deletes int64) bool {
	if !staleRoom(instance, deletes) {
		return false
	}
	if !s.keepOpenFlagSockets(instance) {
		s.dropOutlivedInstance(room, instance, deletes)
	}
	return true
}

func (s *Service) roomOrStale(room string, deletes int64) (live *crdt.Doc, stale bool) {
	live = s.srv.GetDoc(room)
	if live == nil {
		return nil, false
	}
	if s.closeStaleRoom(room, s.instanceOf(live), deletes) {
		return live, true
	}
	return live, false
}

func (s *Service) residentRoomAt(room string, deletes int64) *crdt.Doc {
	if live, stale := s.roomOrStale(room, deletes); !stale {
		return live
	}
	return nil
}

func (s *Service) roomAtGeneration(room string, live *crdt.Doc, generation int64) bool {
	cursor := s.cursorOf(live)
	if cursor != nil && cursor.historyGeneration() == generation {
		return true
	}
	s.catchUps.request(room, catchUpAsked)
	return false
}

func (s *Service) requestOlderRoomCatchUp(room string, generation int64) {
	live := s.srv.GetDoc(room)
	if live == nil {
		return
	}
	if cursor := s.cursorOf(live); cursor != nil && generation > cursor.historyGeneration() {
		s.catchUps.request(room, catchUpAsked)
	}
}

func (s *Service) residentRoomForWrite(write *liveWrite) *crdt.Doc {
	live := s.residentRoomAt(write.artifactID, write.deletes)
	if live != nil && s.roomAtGeneration(write.artifactID, live, write.generation) {
		return live
	}
	return nil
}

func (s *Service) residentRoom(ctx context.Context, room string) (*crdt.Doc, error) {
	return s.residentRoomWithHead(ctx, room, s.readStoredHeadAndDeletes)
}

func (s *Service) residentRoomWithHead(ctx context.Context, room string, readHead func(context.Context, string) (historyHead, int64, error)) (*crdt.Doc, error) {
	live := s.srv.GetDoc(room)
	if live == nil {
		return nil, nil
	}
	if instance := s.instanceOf(live); instance != nil && instance.cursor.droppedRefusal() {
		return nil, nil
	}
	_, deletes, err := readHead(ctx, room)
	if err != nil {
		return nil, err
	}
	return s.residentRoomAt(room, deletes), nil
}
