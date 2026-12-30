package docs

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Service) readStoredHeadAndDeletes(ctx context.Context, artifactID string) (head, deletes int64, err error) {
	var q store.Queryer
	if tx, joined := txFromContext(ctx); joined {
		q = tx
	} else {
		rooms, err := s.store.Pool.Rooms()
		if err != nil {
			return 0, 0, fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
		}
		q = rooms
	}
	head, deletes, err = currentHeadAndDeletes(ctx, q, artifactID)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return 0, 0, ctxErr
		}
		return 0, 0, fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
	}
	return head, deletes, nil
}

func (s *Service) readBackgroundRoomHeadAndDeletes(ctx context.Context, room string) (head, deletes int64, err error) {
	rooms, err := s.store.Pool.Rooms()
	if err != nil {
		return 0, 0, err
	}
	err = runBackgroundTx(ctx, "read a resident document room's stored head", rooms.Begin, func(ctx context.Context, tx pgx.Tx) error {
		head, deletes, err = currentHeadAndDeletes(ctx, tx, room)
		return err
	})
	if err != nil {
		return 0, 0, err
	}
	return head, deletes, nil
}

func (s *Service) roomHoldsHead(live *crdt.Doc, head int64) bool {
	cursor := s.cursorOf(live)
	return cursor == nil || cursor.heldThrough() >= head
}

func (s *Service) roomHeld(room string) bool {
	return s.srv.GetDoc(room) != nil || slices.Contains(s.srv.Rooms(), room)
}

const publishedLossTimeout = 10 * time.Second

func (s *Service) recordPublishedLoss(write *liveWrite) {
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
	lost, err := s.lostAtStoredHead(ctx, rooms, write)
	if err != nil {
		s.log().Warn("dispatch: read a published write's text back from the document", "room", write.artifactID, "error", LoggedError(err))
		return
	}
	write.lost, write.lostVerdict = lost, true
}

func (s *Service) lostAtStoredHead(ctx context.Context, rooms *pgxpool.Pool, write *liveWrite) ([]int, error) {
	room := write.artifactID
	if live := s.residentRoomForWrite(write); live != nil {
		outcome, err := s.catchUpRoomFromPool(ctx, rooms, room, live)
		if outcome == catchUpReplaced {
			s.catchUps.request(room, catchUpAsked)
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
