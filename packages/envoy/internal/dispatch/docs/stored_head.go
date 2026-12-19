package docs

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The stored head - the greatest version a document's stored history holds - is what this
// process's view of a document is judged against while another envoy-dispatch process writes the
// same document: what a read compares a resident room's cursor against (readStoredHeadAndDeletes,
// roomHoldsHead, docTree), what a write's fork is read against under the document's lock, which
// its transaction takes with that head and holds to its end (readFork, roomBehindHead), what a
// committed write's lost operations are judged on (lostAtStoredHead), what a published write's
// lost operations are judged on (recordPublishedLoss), and what the other processes are asked to
// store before any of that is read (flushOtherRooms).
// A room of this process is the head only while it holds every stored row (roomCursor,
// roomCatchUps); behind it, a read takes the stored document merged with the updates only that
// room holds instead (storedWithUpdates), and waits for no catch-up.

// flushOtherRooms has every other envoy-dispatch process that holds a room of artifactID store the
// updates that room has applied (a flush query, room_query.go), and waits for their answers, for
// at most roomQueryWait. A write forked after it - from the store, or from this process's room once
// it is at the head (readFork) - then holds every update any process applied before it asked: an
// edit whose target a person on another process has just deleted fails as it would on one process
// (ErrQuoteNotFound), rather than writing into a paragraph that is gone.
//
// What the wait holds, and why it cannot deadlock: the calling transaction's own connection
// (ledger.tx, through which it reads the members, so it takes no second connection of the pool),
// and no lock of this document - not its owner row, not its writer slot, not its advisory lock.
// The query goes through the process's NOTIFY sender, its own connection, and is delivered at
// once, not at the transaction's commit. What a member's flush waits on is its room's appends,
// which take this document's advisory lock and a key-share lock on its artifact row, neither of
// which the caller holds. A caller holding the advisory lock is a mistake in the lock order the
// flush depends on; the query reads that from the database and skips the flush rather than wait
// out every member (roomQueries.ask). The members, and that read, are the ones the transaction's
// copies read read ahead of the write where it did (blockWriteReads), which this takes rather
// than reading them again.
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

// readStoredHeadAndDeletes is the stored head a read of artifactID compares a resident room's
// cursor against (roomHoldsHead): the greatest stored version, as the gate and a version capture
// read it (currentUpdateCursor), and the document's count of deletes (artifact_deletions.delete_count) in
// the same statement (currentHeadAndDeletes), which the read judges the room's instance by
// (residentRoomAt). It reads through the caller's transaction when there is one, since a second
// connection of the shared pool taken under it is what deadlocks the pool
// (poolguard.ErrNestedAcquire), and otherwise on the pool that owns loads, as a cold read reads the
// store's stamp (PgVersioned.DocumentStamp), so a caller holding a pooled connection it did not
// join, settlement's transaction, takes no second one either. It takes no lock and waits for
// nothing. It is the one place a read learns the head.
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

// roomHoldsHead reports whether live, a resident room, holds every stored update through head:
// its cursor's contiguous run (roomCursor.heldThrough) stands at or past it. Each cursor advance
// follows the update into the document, so a room it reports holds that much, and a room only
// gains updates, so it holds them for every read after this. A room behind head is missing an
// update another process stored that its catch-up has not applied yet (roomCatchUps), and a read
// takes the stored document merged with the updates only that room holds (storedWithUpdates,
// unstoredShare) rather than wait for that catch-up: what it reads is then that room's own text
// and what another process stored on top of it, so the read is older than neither. A browser's own
// append is enough to leave a room judged behind - its commit raises the head and its cursor
// takes that version a moment later (appendUpdate) - and the merge is why such a read answers
// with the keystroke that append has not stored yet rather than taking it back. A room that
// keeps no cursor is not judged behind: nothing says it is (roomBehindHead).
func (s *Service) roomHoldsHead(live *crdt.Doc, head int64) bool {
	cursor := s.cursorOf(live)
	return cursor == nil || cursor.heldThrough() >= head
}

// roomHeld reports whether this process holds a room of room, resident or still loading.
func (s *Service) roomHeld(room string) bool {
	return s.srv.GetDoc(room) != nil || slices.Contains(s.srv.Rooms(), room)
}

// publishedLossTimeout bounds what recordPublishedLoss reads: the other processes' flush, a
// catch-up of this process's room, or a load of the stored document. The write's writer slot is
// held until it returns. It runs on the service's clock (Deps.Clock): the real clock in
// production, and in a test a fake the test moves, so a check the test holds ends only where it
// moves it.
const publishedLossTimeout = 10 * time.Second

// recordPublishedLoss judges, once the write is committed and published, which of the write's
// operations the document at its stored head no longer holds, and records it: the lost-edit
// check's second window, a concurrent change that landed between the version render and this
// publish. Nothing can be rolled back here - the update is durable and the version written - so
// the verdict rides the caller's response instead (Ledger.LostOps).
//
// A write that inserted no text reaches the verdict too, an empty one: a delete, a replace that
// only shortens, a retype, an operation that changed nothing - none of them wrote anything a
// concurrent change could remove, so "nothing was lost" is a statement this can make without
// reading the document, and it is the one those edits deserve. Only a check that could not read
// the document, or a document holding a tree too deep to read, leaves no verdict, which the caller
// reports as undetermined.
//
// A person on another process can have deleted what the write inserted, in a room this process
// never holds. So first every other process holding a room of the document makes its updates
// durable (a second flush, flushOtherRooms's query, asked now that the write holds no lock), and
// the verdict is judged on the document at the stored head: this process's room, caught up to the
// head first when another process is a member (catchUpRoom), or, with no room here or one that
// could not be caught up, the stored document itself, read without loading a room (on the pool
// document loads use: other writers waiting for this write's slot hold the shared pool's
// connections).
//
// The read is a point-in-time statement, as the spec says it must be: a deletion landing after it
// is not reported, and a deletion landing before it is. A room is read as of one moment under its
// document lock (readLive), since the room's peers write it while the check walks it, and the walk
// (pmdoc.AuthoredTextRuns) takes no lock. The check reads the write's own blocks inside one read
// of the live document through its cached fragment (readLive) rather than copying the whole
// document. It takes no Yjs transaction of its own, which would hold the room's write lock, and so
// every browser's update to the room, for the whole walk.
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
		// Whether another process holds the document is unknown, so the verdict reads the head.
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

// lostAtStoredHead is write's lost operations on the document at its stored head: this process's
// room - caught up through rooms first when others says another process may have stored what it
// lacks - the write's own document where the head is still the write's own commit
// (lostAtTheWritesOwnCommit), or the stored document when neither stands. A stale room is absent
// through residentRoomAt, by the count the write's read found (liveWrite.deletes).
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
