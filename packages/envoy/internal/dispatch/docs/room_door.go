package docs

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	live, _, err := s.residentRoomAndHead(ctx, room)
	return live, err
}

func (s *Service) residentRoomAndHead(ctx context.Context, room string) (*crdt.Doc, historyHead, error) {
	return s.residentRoomWithHead(ctx, room, s.readStoredHeadAndDeletes)
}

func (s *Service) residentRoomWithHead(ctx context.Context, room string, readHead func(context.Context, string) (historyHead, int64, error)) (*crdt.Doc, historyHead, error) {
	live := s.srv.GetDoc(room)
	if live == nil {
		return nil, historyHead{}, nil
	}
	if instance := s.instanceOf(live); instance != nil && instance.cursor.droppedRefusal() {
		return nil, historyHead{}, nil
	}
	stored, deletes, err := readHead(ctx, room)
	if err != nil {
		return nil, historyHead{}, err
	}
	return s.residentRoomAt(room, deletes), stored, nil
}

const openRoomWait = time.Second

type openRoomWaited struct {
	spent time.Duration
}

type openRoomWaitedKey struct{}

func (w *openRoomWaited) left() time.Duration {
	return openRoomWait - w.spent
}

func openRoomWaitedOf(ctx context.Context) *openRoomWaited {
	if waited, ok := ctx.Value(openRoomWaitedKey{}).(*openRoomWaited); ok {
		return waited
	}
	return &openRoomWaited{}
}

func (w *liveWrite) waitedForOpenRoom() *openRoomWaited {
	if w.waited == nil {
		w.waited = &openRoomWaited{}
	}
	return w.waited
}

func (s *Service) awaitOpenRoom(ctx context.Context, waited *openRoomWaited, catchUp func(wait context.Context) (catchUpOutcome, error)) (outcome catchUpOutcome, late bool, err error) {
	started := s.clock.Now()
	wait, cancel := s.clock.WithTimeout(ctx, waited.left())
	defer cancel()
	outcome, err = catchUp(wait)
	waited.spent += s.clock.Now().Sub(started)
	return outcome, err != nil && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded), err
}

func (s *Service) readyOpenRoom(ctx context.Context, q store.Queryer, room string, live *crdt.Doc, waited *openRoomWaited, where string, catchUp func(wait context.Context) (catchUpOutcome, error)) (bool, error) {
	if waited.left() <= 0 {
		return false, nil
	}
	deletes, _, err := readDeletes(ctx, q, room)
	if err != nil {
		return false, err
	}
	if s.residentRoomAt(room, deletes) != live {
		return false, nil
	}
	loaded := accesslog.EditOf(ctx).Load()
	outcome, late, err := s.awaitOpenRoom(ctx, waited, catchUp)
	if errors.Is(err, errCatchUpHeld) {
		return false, nil
	}
	if err != nil || outcome != catchUpCurrent {
		loaded()
	}
	if late {
		s.log().Warn("dispatch: a write loads its document itself, because the open one was not free in time", "room", room, "where", where, "waited_ms", waited.spent.Milliseconds(), "error", err)
		return false, nil
	}
	if err != nil || outcome == catchUpGone || outcome == catchUpReplaced {
		return false, err
	}
	s.noteRoomUse(room)
	return true, nil
}

func (s *Service) openRoomForLossCheck(ctx context.Context, rooms store.SeparatePool, write *liveWrite, live *crdt.Doc) (outcome catchUpOutcome, err error) {
	room, waited := write.artifactID, write.waitedForOpenRoom()
	if waited.left() > 0 {
		outcome, _, err = s.awaitOpenRoom(ctx, waited, func(wait context.Context) (catchUpOutcome, error) {
			return s.catchUpRoomFromPool(ctx, wait, rooms, room, live)
		})
	} else {
		outcome, err = s.catchUpFreeRoomFromPool(ctx, rooms, room, live)
	}
	if err != nil && ctx.Err() == nil {
		s.log().Warn("dispatch: a write looks for its text in the stored document, because the open one could not be caught up", "room", room, "waited_ms", waited.spent.Milliseconds(), "error", LoggedError(err))
	}
	return outcome, err
}

func (s *Service) readyInTransaction(ctx context.Context, tx pgx.Tx, write *liveWrite, live *crdt.Doc) (bool, error) {
	waited, take := write.waitedForOpenRoom(), lockCatchUp
	if preloadedEditOf(ctx, write.artifactID) != nil {
		waited, take = &openRoomWaited{}, tryCatchUp
	}
	return s.readyOpenRoom(ctx, tx, write.artifactID, live, waited, "under the write's lock", func(wait context.Context) (catchUpOutcome, error) {
		return s.catchUpRoomTaking(ctx, wait, take, tx, write.artifactID, live)
	})
}

func mayReadyInTransaction(ctx context.Context, tx pgx.Tx, room string) bool {
	return pendingRoomOf(ctx, tx, room) == nil && !ledgerFrom(ctx).writes.Sealed()
}
