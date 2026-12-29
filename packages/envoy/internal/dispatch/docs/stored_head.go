package docs

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Service) flushOtherRooms(ctx context.Context, ledger *Ledger, artifactID string) error {
	// kept for one release: roll-window-attributes
	// kept for one release: stored-ask-state
	if read, ahead := ledger.takeMembersAhead(artifactID); ahead {
		_, _, _, err := s.roomQueries.askRead(ctx, read, artifactID, roomQueryFlush)
		return err
	}
	_, _, err := s.roomQueries.ask(ctx, ledger.tx, artifactID, roomQueryFlush)
	return err
}

type askedBeforeLockKey struct{}

// LoadBeforeLock asks the other processes to store their rooms' updates of the document, before the
// caller's transaction takes a lock that would then be held for as long as one of them stays silent.
// A write joined under the context it returns does not ask again. What another process takes after
// its answer is judged by refuseLostWrite.
func (s *Service) LoadBeforeLock(ctx context.Context, artifactID string) (context.Context, error) {
	rooms, err := s.store.Pool.Rooms()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
	}
	if _, _, err := s.roomQueries.ask(ctx, rooms, artifactID, roomQueryFlush); err != nil {
		return nil, err
	}
	return context.WithValue(ctx, askedBeforeLockKey{}, artifactID), nil
}

func askedBeforeLock(ctx context.Context, artifactID string) bool {
	asked, _ := ctx.Value(askedBeforeLockKey{}).(string)
	return asked == artifactID
}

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
	ctx, cancel := s.clock.WithTimeout(context.Background(), max(publishedLossTimeout, s.roomQueries.answerWait()))
	defer cancel()
	rooms, err := s.store.Pool.Rooms()
	if err != nil {
		s.log().Warn("dispatch: reach the document store to judge a published write's text", "room", write.artifactID, "error", err)
		return
	}
	_, others, err := s.roomQueries.ask(ctx, rooms, write.artifactID, roomQueryFlush)
	if err != nil {
		s.log().Warn("dispatch: ask the other processes to store their rooms' updates before judging a published write's text",
			"room", write.artifactID, "error", err)
		others = true
	}
	lost, err := s.lostAtStoredHead(ctx, rooms, write, others)
	if err != nil {
		s.log().Warn("dispatch: read a published write's text back from the document", "room", write.artifactID, "error", LoggedError(err))
		return
	}
	write.lost, write.lostVerdict = lost, true
}

func (s *Service) lostAtStoredHead(ctx context.Context, rooms store.Queryer, write *liveWrite, others bool) ([]int, error) {
	room := write.artifactID
	if live := s.residentRoomForWrite(write); live != nil {
		current := true
		if others {
			outcome, err := s.catchUpRoom(ctx, rooms, room, live)
			if outcome == catchUpReplaced {
				s.catchUps.request(room, catchUpAsked)
			}
			current = err == nil && (outcome == catchUpCurrent || outcome == catchUpApplied)
		}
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
