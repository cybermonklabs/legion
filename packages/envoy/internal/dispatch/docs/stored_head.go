package docs

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Service) readStoredHeadAndDeletes(ctx context.Context, artifactID string) (stored historyHead, deletes int64, err error) {
	var q store.Queryer
	if tx, joined := txFromContext(ctx); joined {
		q = tx
	} else {
		checks, err := s.store.Pool.DocumentChecks()
		if err != nil {
			return historyHead{}, 0, fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
		}
		q = checks
	}
	stored, deletes, err = currentHistoryHead(ctx, q, artifactID)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return historyHead{}, 0, ctxErr
		}
		return historyHead{}, 0, fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
	}
	return stored, deletes, nil
}

func (s *Service) readBackgroundRoomHeadAndDeletes(ctx context.Context, room string) (stored historyHead, deletes int64, err error) {
	rooms, err := s.store.Pool.Rooms()
	if err != nil {
		return historyHead{}, 0, err
	}
	err = runBackgroundTx(ctx, "read a resident document room's stored head", rooms.Begin, func(ctx context.Context, tx pgx.Tx) error {
		stored, deletes, err = currentHistoryHead(ctx, tx, room)
		return err
	})
	if err != nil {
		return historyHead{}, 0, err
	}
	return stored, deletes, nil
}

func (s *Service) backgroundRoomShare(ctx context.Context, room string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, store.ServerTransactionBound)
	defer cancel()
	live, err := s.residentRoomWithHead(ctx, room, s.readBackgroundRoomHeadAndDeletes)
	if err != nil || live == nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.unstoredShare(room, live)
}

func (s *Service) roomHoldsHead(live *crdt.Doc, stored historyHead) bool {
	cursor := s.cursorOf(live)
	return cursor == nil || (cursor.historyGeneration() >= stored.generation && cursor.heldThrough() >= stored.head)
}

func (s *Service) roomHeld(room string) bool {
	return s.srv.GetDoc(room) != nil || slices.Contains(s.srv.Rooms(), room)
}

const (
	publishedLossTimeout     = 10 * time.Second
	publishedLossRoomTimeout = publishedLossTimeout / 2
)

func (s *Service) recordPublishedLoss(write *liveWrite, written *crdt.Doc) {
	if write.loss == nil {
		write.lost, write.lostVerdict = nil, true
		return
	}
	ctx, cancel := s.clock.WithTimeout(context.Background(), publishedLossTimeout)
	defer cancel()
	rooms, err := s.store.Pool.Rooms()
	if err != nil {
		s.log().Warn("dispatch: reach the document store to judge a published write's text", "room", write.artifactID, "error", err)
		return
	}
	lost, err := s.lostAtStoredHead(ctx, rooms, write, written)
	if err != nil {
		s.log().Warn("dispatch: read a published write's text back from the document", "room", write.artifactID, "error", LoggedError(err))
		return
	}
	write.lost, write.lostVerdict = lost, true
}

func (s *Service) lostAtStoredHead(ctx context.Context, rooms store.SeparatePool, write *liveWrite, written *crdt.Doc) ([]int, error) {
	room := write.artifactID
	if live := s.residentRoomForWrite(write); live != nil {
		roomCtx, cancel := s.clock.WithTimeout(ctx, publishedLossRoomTimeout)
		outcome, err := s.catchUpRoomFromPool(roomCtx, rooms, room, live)
		cancel()
		if outcome == catchUpReplaced {
			s.catchUps.request(room, catchUpAsked)
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, err
			}
			s.log().Warn("dispatch: catch a room up to judge a published write's text, which is read from the stored document instead", "room", room, "error", LoggedError(err))
		}
		current := err == nil && (outcome == catchUpCurrent || outcome == catchUpApplied)
		if current {
			var lost []int
			var lossErr error
			if err := s.readLive(live, func(_ *crdt.ApplyView, fragment *crdt.YXmlFragment) {
				lost, lossErr = write.loss.lostInFragment(fragment)
			}); err != nil {
				return nil, fmt.Errorf("read the room: %w", err)
			}
			return lost, lossErr
		}
	}
	if written != nil && len(write.versions) > 0 {
		stored, deletes, err := currentHistoryHead(ctx, rooms, room)
		if err != nil {
			return nil, err
		}
		if stored.head == int64(write.versions[len(write.versions)-1]) && stored.generation == write.generation && deletes == write.deletes {
			return write.loss.lost(written)
		}
	}
	loaded, err := s.persistence.Load(ctx, room)
	if err != nil {
		return nil, fmt.Errorf("load the stored document: %w", err)
	}
	doc := newDocumentCopy()
	if len(loaded.Update) > 0 {
		if err := decodeStoredState(doc, loaded.Update); err != nil {
			return nil, fmt.Errorf("decode the stored document: %w", err)
		}
	}
	return write.loss.lost(doc)
}
