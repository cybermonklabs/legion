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
	ctx, cancel := s.clock.WithTimeout(context.Background(), publishedLossTimeout)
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
	if live := s.residentRoomAt(room, write.deletes); live != nil {
		current := true
		if others {
			outcome, err := s.catchUpRoom(ctx, rooms, room, live)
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
	if lost, judged, err := s.lostAtTheWritesOwnCommit(ctx, write); judged || err != nil {
		return lost, err
	}
	// Load the stored head when neither a current room nor the write's own document can
	// answer the judgement. Count this whole load with the loss tag.
	currentBlockWork().loadedState(blockWorkLossState)
	loaded, err := s.persistence.Load(ctx, room)
	if err != nil {
		return nil, fmt.Errorf("load the stored document: %w", err)
	}
	doc := newDocumentCopy()
	if len(loaded.Update) > 0 {
		if err := crdt.ApplyUpdateV1(doc, loaded.Update, nil); err != nil {
			return nil, fmt.Errorf("decode the stored document: %w", err)
		}
	}
	return write.loss.lost(doc)
}

// lostAtTheWritesOwnCommit is write's lost operations judged on the document the write holds of
// its own - a cold write's private document, the stored history it decoded (coldFork) - with its
// updates applied, and judged true where that document is the stored head: the write's last
// append is the greatest stored version, so nothing has been appended since its commit and the
// head is the state the write left. It reads that state in one speculation that restores the
// document, so a cold write still at its own commit needs no second load.
//
// It answers judged false where the write holds no document of its own, where it appended
// nothing, where the document has been deleted since its read, and where the head has moved since
// its last append - another process stored an update after the commit - and the verdict then loads
// the stored head. That cursor is read after
// the other processes have stored their rooms' updates
// (recordPublishedLoss), so an update one of them held is already in it; the read is one row of
// the stored history's numbering and no load of the document.
func (s *Service) lostAtTheWritesOwnCommit(ctx context.Context, write *liveWrite) ([]int, bool, error) {
	if write.private == nil || len(write.versions) == 0 {
		return nil, false, nil
	}
	head, deletes, err := s.readStoredHeadAndDeletes(ctx, write.artifactID)
	if err != nil {
		return nil, false, err
	}
	if head != int64(write.versions[len(write.versions)-1]) || deletes != write.deletes {
		return nil, false, nil
	}
	lost, applyErr, readErr := lostInState(write.loss, write.private, write.priors())
	if applyErr != nil {
		return nil, true, applyErr
	}
	return lost, true, readErr
}
