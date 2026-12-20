package docs

import (
	"context"

	"github.com/reearth/ygo/crdt"
)

// The one door to a resident room. A room instance takes part in what this process reads, joins or
// forks only while its count of the document's deletes (roomCursor.deletes, the count of
// artifact_deletions.delete_count its load read) is the row's, and while it holds no update the
// store never will, one the gate refused or one ygo logged unobserved (roomCursor.refusalDropped):
// an instance that loaded before a delete the document has had since holds what its browsers typed
// while the document was deleted, a restore clears the mark that said so, and what such a room
// holds is never the document's. Such an instance is stale, and every reader of ygo's room map
// that takes document state from a room - a read of the text, a fork for a write, the loss check
// of an edit, a peer process's query, a socket's join - asks this door rather than the map
// (Server.GetDoc), which answers a stale instance as absent and closes it as a writer that finds
// it outlived does (dropOutlivedInstance). A reader that needs no count reads the map directly:
// one that only closes, counts or compares rooms, or tests whether one is resident, and takes no
// document state from it. A new reader of the map that takes state from a room goes through here.
//
// The row's count is read with the document's head in one statement where the reader reads the
// head too (readStoredHeadAndDeletes), through the caller's transaction when there is one, and by
// the writer under the document's advisory lock where it holds it (headUnderDocumentLock). A
// reader that holds no lock does not take it for the read: the lock would make a read of the text
// wait behind every append of the room, and a count read at one moment is as good as the delete's
// commit that moved it, which no lock orders a read against.

// staleRoom reports whether instance, a room instance a reader is about to take document state
// from or a socket is about to join, is stale against deletes, the document's own count of
// deletes: it was loaded at a lower count (roomCursor.outlivedDelete), or it holds an update the
// store never will and has not closed yet (roomCursor.refusalDropped), whose close whoever marked
// it starts (refuseDeletedDocumentAppend, refuseClosedIssueAppend, or failRoom for a commit ygo
// logged unobserved, classifyDrained). A nil instance is not stale.
func staleRoom(instance *roomInstance, deletes int64) bool {
	return instance != nil && (instance.cursor.outlivedDelete(deletes) || instance.cursor.droppedRefusal())
}

// closeStaleRoom starts the close of instance when it is stale (staleRoom) and answers whether it
// is. An instance that outlived a delete is marked as one that dropped an update, and its close
// is started at once, as a writer that finds it outlived does (dropOutlivedInstance).
func (s *Service) closeStaleRoom(room string, instance *roomInstance, deletes int64) bool {
	if !staleRoom(instance, deletes) {
		return false
	}
	s.dropOutlivedInstance(room, instance, deletes)
	return true
}

// roomOrStale is the room resident for room, and whether it is stale against deletes, the count of
// the document's deletes the caller read: a stale room is closed here (closeStaleRoom), and the
// caller that joins sockets refuses the join, where every other caller takes the room as absent
// (residentRoomAt). A room that is not resident is nil and not stale. A room no load listed an
// instance of has no count to judge, and is the room it was.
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

// residentRoomAt is the room resident for room that a reader may take document state from, nil
// where none is resident or the one that is, is stale against deletes, the document's count of
// deletes the caller read, under the document's lock where it holds it, or in the statement that
// read the head (readStoredHeadAndDeletes). A caller that gets nil reads the stored document
// instead, as it does for a document no room holds.
func (s *Service) residentRoomAt(room string, deletes int64) *crdt.Doc {
	if live, stale := s.roomOrStale(room, deletes); !stale {
		return live
	}
	return nil
}

// residentRoom is residentRoomAt for a reader that has not read the count: it reads it, in the
// caller's transaction or on the pool that owns loads (readStoredHeadAndDeletes' querier), and
// only for a room that is resident and holds no update the store never will, since a room that
// holds one is stale whatever the count is and a document no room holds costs the reader no query.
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
