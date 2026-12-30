package docs

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Service) askBeforeLock(ctx context.Context, artifactID string) error {
	var read roomMembersRead
	if err := loadTimedOut(store.Within(ctx, s.log(), coldReadTimeout, "the read of the processes to ask before an edit", func(ctx context.Context) error {
		rooms, err := s.store.Pool.Rooms()
		if err != nil {
			return err
		}
		conn, err := rooms.Acquire(ctx)
		if err != nil {
			return err
		}
		defer conn.Release()
		read, err = readRoomQueryMembers(ctx, conn, artifactID, true)
		return err
	})); err != nil {
		return err
	}
	_, err := s.roomQueries.askRead(ctx, read, artifactID, roomQueryFlush)
	return err
}

func (s *Service) flushOtherRooms(ctx context.Context, ledger *Ledger, artifactID string) (answered []string, silent bool, err error) {
	// kept for one release: stored-ask-state
	read, ahead := ledger.takeMembersAhead(artifactID)
	if !ahead {
		if read, err = readRoomQueryMembers(ctx, ledger.tx, artifactID, true); err != nil {
			return nil, false, err
		}
	}
	asked, err := s.roomQueries.askRead(ctx, read, artifactID, roomQueryFlush)
	for _, answer := range asked.answers {
		answered = append(answered, answer.process)
	}
	return answered, len(asked.unanswered) > 0 && !read.locked, err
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

func (s *Service) recordPublishedLoss(write *liveWrite, written *crdt.Doc) {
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
	asked, err := s.roomQueries.askMembers(ctx, rooms, write.artifactID, roomQueryFlush)
	left := slices.ContainsFunc(write.answered, func(process string) bool { return !slices.Contains(asked.others, process) })
	others := len(asked.others) > 0 || left
	if err != nil {
		s.log().Warn("dispatch: ask the other processes to store their rooms' updates before judging a published write's text",
			"room", write.artifactID, "error", err)
		others = true
	}
	lost, err := s.lostAtStoredHead(ctx, rooms, write, others, written)
	if err != nil {
		s.log().Warn("dispatch: read a published write's text back from the document", "room", write.artifactID, "error", LoggedError(err))
		return
	}
	if others && (left || !asked.sent) && len(lost) == 0 {
		return
	}
	write.lost, write.lostVerdict = lost, true
}

func (s *Service) lostAtStoredHead(ctx context.Context, rooms store.Queryer, write *liveWrite, others bool, written *crdt.Doc) ([]int, error) {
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
