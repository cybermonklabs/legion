package docs

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func staleRoom(instance *roomInstance, deletes int64) bool {
	return instance != nil && (instance.cursor.outlivedDelete(deletes) || instance.cursor.droppedRefusal())
}

func (s *Service) closeStaleRoom(room string, instance *roomInstance, deletes int64) bool {
	if !staleRoom(instance, deletes) {
		return false
	}
	s.dropOutlivedInstance(room, instance, deletes)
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
	live := s.srv.GetDoc(room)
	if live == nil {
		return nil, nil
	}
	if instance := s.instanceOf(live); instance != nil && instance.cursor.droppedRefusal() {
		return nil, nil
	}
	_, deletes, err := s.readStoredHeadAndDeletes(ctx, room)
	if err != nil {
		return nil, err
	}
	return s.residentRoomAt(room, deletes), nil
}

// readyOpenRoom brings the open document live to the stored head from the newer rows alone, and
// answers whether an edit can start from it. It never asks for the close of a document whose
// history was replaced: that close refuses writes while it runs, and would refuse the very edit
// that asks.
func (s *Service) readyOpenRoom(ctx context.Context, q store.Queryer, room string, live *crdt.Doc) (bool, error) {
	deletes, _, err := readDeletes(ctx, q, room)
	if err != nil {
		return false, err
	}
	if s.residentRoomAt(room, deletes) != live {
		return false, nil
	}
	outcome, err := s.catchUpRoom(ctx, q, room, live)
	if err != nil || outcome == catchUpGone || outcome == catchUpReplaced {
		return false, err
	}
	s.noteRoomUse(room)
	return true, nil
}

// mayReadyInTransaction is false where tx could read rows that are not committed, or is ending:
// neither may reach an open document.
func mayReadyInTransaction(ctx context.Context, tx pgx.Tx, room string) bool {
	return pendingRoomOf(ctx, tx, room) == nil && !ledgerFrom(ctx).writes.Sealed()
}
