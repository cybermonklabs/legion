package docs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

// documentDeletedCloseCode closes a document websocket whose page carries a lower count of deletes
// than the document's (DOCUMENT_DELETED_CLOSE_CODE in packages/contracts), which the dashboard
// reads as "this document was deleted since you opened it": it stops the provider, drops its copy
// of the document and reads the document again, whose answer carries the count the next
// connection takes, and that connection's sweep drops the edits its browser kept at a lower count.
// The pinned @hocuspocus/provider 2.15 reconnects on every code but 4401, 4403 and 1009, so the
// page's own stop is what ends the reconnect with the stale count.
const documentDeletedCloseCode = contracts.DocumentDeletedCloseCode

// deleteCountParameter is the query parameter of a document socket's URL that carries the count of
// the document's deletes (artifact_deletions.delete_count) the page read with the document's text
// (artifactText.DeleteCount in the API). A page of the build before this one sends none.
const deleteCountParameter = "delete_count"

// documentAdmissionRevokedCloseCode closes a document websocket the server will not let join the
// room that is resident for its document (DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE in
// packages/contracts): the provider reconnects on it, and the reconnect is admitted again.
const documentAdmissionRevokedCloseCode = contracts.DocumentAdmissionRevokedCloseCode

// admitDeleteFence is the part of a document socket's admission that holds the socket to the
// document's count of deletes (artifact_deletions.delete_count): the page's, and the room's it would join.
// It runs once the document is found live, before the socket takes a place under any cap or loads
// anything, so a refusal has nothing to give back. It answers refused true when it has answered the
// request, and fence otherwise, which the socket keeps for the answer to its token.
//
// A writer takes part only while its count equals the row's current count, and one with a lower
// count is stale: it is dropped or closed, and never synced with. Two writers meet here.
//
// The page. A request that carries no count is admitted as every request was before the parameter
// existed. A carried count that is not a whole number from 0 is refused 400. One below the row's
// (readLiveDeletes) is refused with documentDeletedCloseCode before anything of the document is
// sent (refuseDeletedSinceOpened), since the page read the document before a delete that has
// committed since: what the page holds of it, and what it typed while the document was deleted, is
// no longer the document's, and a restore that cleared the mark would leave nothing else to refuse
// it by. A count at the row's, or above it, is the count of a page that read the document after the
// delete.
//
// The room. A resident room instance that loaded at a lower count than the row's, or that has
// dropped an update the gate refused and not closed yet, holds what its browsers typed while the
// document was deleted, or what the store never will, and it is about to close. A page that joined
// it would be handed that text by the room's first frames, and would send it to the room that
// loads next, whose gate has no count to refuse it by. So such an instance is closed here, as a
// writer that finds it outlived closes it (dropOutlivedInstance), and the socket is closed before
// anything of it is sent, with a code on which the provider reconnects (refuseStaleRoom): its
// reconnect, with the document the page held before, is admitted to an instance loaded from the
// store. This holds for a page that sent no count as well, since the room is stale whoever joins
// it, and the row is read for it only where a room is resident.
//
// Each of those answers tells the document from a room nobody holds, so each first asks whether an
// access change heard since the admission read what person sees took the room from them
// (refuseLost), after the read it answers from, and such a person is answered 404 as a room nobody
// holds.
func (s *Service) admitDeleteFence(w http.ResponseWriter, r *http.Request, person, room string, sight *admissionSight) (fence deleteFence, refused bool) {
	query := r.URL.Query()
	var count int64
	if query.Has(deleteCountParameter) {
		var err error
		count, err = strconv.ParseInt(query.Get(deleteCountParameter), 10, 64)
		if err != nil || count < 0 {
			if !s.refuseLost(w, r, person, room, sight) {
				http.Error(w, deleteCountParameter+" is the document's count of deletes, a whole number from 0", http.StatusBadRequest)
			}
			return deleteFence{}, true
		}
		fence.page = &count
	}
	if fence.page == nil && s.srv.GetDoc(room) == nil {
		return fence, false
	}
	deletes, err := readLiveDeletes(r.Context(), s.queryFrom(r.Context()), room)
	if errors.Is(err, pgx.ErrNoRows) {
		// The document was deleted, or has gone, since the read of its issue a moment ago.
		http.Error(w, "document not found", http.StatusNotFound)
		return deleteFence{}, true
	}
	if s.refuseLost(w, r, person, room, sight) {
		return deleteFence{}, true
	}
	switch {
	case err != nil:
		http.Error(w, ErrServiceUnavailable.Error(), http.StatusServiceUnavailable)
		return deleteFence{}, true
	case fence.page != nil && count < deletes:
		s.refuseDeletedSinceOpened(w, r, room, count, deletes)
		return deleteFence{}, true
	}
	fence.row = &deletes
	// The room is asked for through the one door once the row is read (roomOrStale), so what is
	// judged is the room that is resident now. The door closes a stale instance, and the join,
	// which no other reader may take as absent, is refused: ygo would join the instance.
	if _, stale := s.roomOrStale(room, deletes); stale {
		if !s.refuseLost(w, r, person, room, sight) {
			s.refuseStaleRoom(w, r, room, deletes)
		}
		return deleteFence{}, true
	}
	return fence, false
}

// deleteFence is what a document socket's admission knows of the document's count of deletes: the
// count the page sent (the query's delete_count), nil for a page that sent none, and the row's own
// count (artifact_deletions.delete_count) as the admission read it, nil where it read none: it reads the row
// for a page that sent a count and for a socket to a room that is resident, which is all the
// checks here need it for. The row's count only rises, so the one the admission read is a floor
// of the row's count from then on, and the answer to the socket's token judges the room the socket
// joined by it (closeSocketBehindRoom): a page's count is the page's own word, and a room is never
// judged stale by one that is above the row's.
type deleteFence struct {
	page, row *int64
}

// refuseDeletedSinceOpened completes the upgrade only to close it with documentDeletedCloseCode
// before anything of the document is sent: a browser reads a close code, never the status of a
// refused upgrade. The refusal is logged to the service's logger (s.log).
func (s *Service) refuseDeletedSinceOpened(w http.ResponseWriter, r *http.Request, room string, carried, deletes int64) {
	s.log().Info("dispatch: refuse a document socket whose page read the document before a delete; the page reads it again",
		"room", room, "carried_deletes", carried, "deletes", deletes)
	closeRefusedSocket(w, r, documentDeletedCloseCode, contracts.DocumentDeletedCloseReason, s.srv.CloseFrameTimeout)
}

// refuseStaleRoom completes the upgrade only to close it with documentAdmissionRevokedCloseCode
// before anything of the document is sent, and logs the refusal to the service's logger (s.log).
// The provider reconnects on that code, and the reconnect's admission decides afresh: it finds the
// stale instance gone and the room loaded from the store, or finds it still closing and is
// refused again, as the provider's backoff spaces it.
func (s *Service) refuseStaleRoom(w http.ResponseWriter, r *http.Request, room string, deletes int64) {
	s.log().Info("dispatch: refuse a document socket whose room is behind the document's deletes or has dropped an update; the page connects again to a room loaded from the store",
		"room", room, "deletes", deletes)
	closeRefusedSocket(w, r, documentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason, s.srv.CloseFrameTimeout)
}

// closeSocketBehindRoom closes connection's socket, whose token has just arrived, when the room it
// joined is not the room its page read the document for, and answers whether it did. Two cases:
//
// The page carried a lower count of deletes than the room loaded at. The admission compared the
// page's count with the row's before the room was loaded (admitDeleteFence), and a delete and its
// restore that commit between that read and the load, which records the row's count then
// (roomCursor.deletes), leave a socket in the room whose page read the document before the delete.
//
// The room is stale: it loaded at a lower count than the row's, which the admission read, or it
// has dropped an update the gate refused and has not closed yet (closeStaleRoom). The admission
// found no such instance, and one that was loading then, or that was marked since, is joined by
// the socket, whose page has been sent the room's document by now: ygo queues the room's sync
// before it reads the socket's token.
//
// Either way the page's copy of the document is not the document's, and its edits, those its
// browser kept of the document among them, are not to be stored, and the room's gate cannot tell
// them from any other socket's: the socket is closed with documentDeletedCloseCode through the
// context its admission cancels, as a re-check closes one, which has the page drop its copy and
// read the document again, and answered read-only until it ends, since a close that is on its way
// does not stop the next frame being read. The count a page sends is its own word, and it judges
// no room stale: only the row's count, which the admission read, does. A socket whose admission
// read no row, a page that sent no count to a document no room of which was resident then, is
// judged at its admission alone, and one in a room at the row's count, or above it, is left as it
// is.
//
// A stale room's own close is left until the socket has ended (connectionState.closeAfter): a
// room's close ends every socket in it, and one that reached the socket before its close frame
// would leave the page a dropped connection to reconnect, with the copy of the document it was
// just handed.
func (s *Service) closeSocketBehindRoom(connection *connectionState, room string) bool {
	page, row := connection.fence.page, connection.fence.row
	if row == nil {
		return false
	}
	instance := s.instanceOf(s.srv.GetDoc(room))
	if instance == nil {
		return false
	}
	switch {
	case page != nil && instance.cursor.deletes > *page:
		s.log().Info("dispatch: close a document socket whose page read the document before a delete the room loaded after; the page reads it again",
			"room", room, "carried_deletes", *page, "deletes", instance.cursor.deletes)
	case staleRoom(instance, *row):
		s.log().Info("dispatch: close a document socket that joined a room behind the document's deletes or one that dropped an update; the page reads the document again",
			"room", room, "deletes", *row, "room_deletes", instance.cursor.deletes)
		deletes := *row
		closeStale := func() { s.closeStaleRoom(room, instance, deletes) }
		connection.closeAfter.Store(&closeStale)
	default:
		return false
	}
	connection.admission.cancel(errDeletedSinceOpened)
	return true
}

// errDeletedSinceOpened is the cause closeSocketBehindRoom cancels a socket's request context
// with. ygo reads CloseCode off the cause and sends the peer that close frame before it closes
// the connection.
var errDeletedSinceOpened error = deletedSinceOpened{}

// deletedSinceOpened is that cause's type: an error whose CloseCode ygo sends.
type deletedSinceOpened struct{}

func (deletedSinceOpened) Error() string {
	return "the document was deleted after this document socket's page read it"
}

// CloseCode is the close frame ygo sends the peer: the code on which the dashboard reads the
// document again.
func (deletedSinceOpened) CloseCode() (int, string) {
	return documentDeletedCloseCode, contracts.DocumentDeletedCloseReason
}

// tokenLockWait is how long a socket's token step waits for the document's advisory lock, which a
// settlement or a write holds for as long as it renders, and which a room's append takes for one
// batch. The hook the token step runs in is not cancelled by a client that has gone, so the wait
// is bounded here; a socket that waits it out is closed for its page to reconnect
// (errTokenFenceUnavailable), and its reconnect asks again.
const tokenLockWait = 5 * time.Second

// roomAtRowsCount is the token step's last check of a socket the admission found writable, and the
// one that makes the socket writable: the socket has joined its room read-only (authorize), so
// nothing it sent before this answer was applied to the room, and it takes part in the room only
// where the room's instance carries the count of the document's deletes the row holds now, read
// under the document's advisory lock as every writer of the document reads it (lockDocumentRoom,
// then the count in a statement of its own, which a lock's wait would otherwise leave on the
// snapshot from before it), and has dropped no update the gate refused. The lock is given back at
// once; what holds from then on is the gate, which refuses every run of an instance behind the row
// (gateAppend, roomCursor.outlivedDelete) whichever socket sent it.
//
// A socket that fails the check is closed with documentDeletedCloseCode, as closeSocketBehindRoom
// closes one, its page having been sent a room that is not the room of the document, and answered
// read-only meanwhile; an instance behind the row is closed once the socket has ended
// (connectionState.closeAfter). A document that is deleted or gone is the same answer: the page
// reads it again. A room that has gone from the map, or a lock that could not be taken in time,
// leaves the socket read-only, and the lock's failure closes it with the code on which the
// provider reconnects.
func (s *Service) roomAtRowsCount(ctx context.Context, connection *connectionState, room string) bool {
	instance := s.instanceOf(s.srv.GetDoc(room))
	if instance == nil {
		return false
	}
	deletes, err := s.readDeletesUnderLock(ctx, room)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		connection.admission.cancel(errDeletedSinceOpened)
		return false
	case err != nil:
		s.log().Warn("dispatch: close a document socket whose token step could not read the document's count of deletes under its lock; the page connects again",
			"room", room, "error", err)
		connection.admission.cancel(errTokenFenceUnavailable)
		return false
	case instance.cursor.deletes == deletes && !instance.cursor.droppedRefusal():
		return true
	}
	s.log().Info("dispatch: close a document socket whose room is not the document's at the count of deletes its token step read under the lock; the page reads the document again",
		"room", room, "deletes", deletes, "room_deletes", instance.cursor.deletes)
	if staleRoom(instance, deletes) {
		closeStale := func() { s.closeStaleRoom(room, instance, deletes) }
		connection.closeAfter.Store(&closeStale)
	}
	connection.admission.cancel(errDeletedSinceOpened)
	return false
}

// readDeletesUnderLock is the document's count of deletes (artifact_deletions.delete_count) as read under
// its advisory lock, which a delete takes before it writes its mark and a restore before it
// clears it, in a transaction of its own that ends here. A deleted or gone document is
// pgx.ErrNoRows (readLiveDeletes).
func (s *Service) readDeletesUnderLock(ctx context.Context, room string) (int64, error) {
	ctx, cancel := s.clock.WithTimeout(ctx, tokenLockWait)
	defer cancel()
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin the read of a document's count of deletes under its lock: %w", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := lockDocumentRoom(ctx, tx, room); err != nil {
		return 0, err
	}
	return readLiveDeletes(ctx, tx, room)
}

// errTokenFenceUnavailable is the cause a socket's request context is cancelled with when its
// token step could not read the count under the lock. ygo sends the peer the close frame the cause
// names, on which the provider reconnects.
var errTokenFenceUnavailable error = tokenFenceUnavailable{}

// tokenFenceUnavailable is that cause's type: an error whose CloseCode ygo sends.
type tokenFenceUnavailable struct{}

func (tokenFenceUnavailable) Error() string {
	return "the document's count of deletes could not be read under its lock"
}

// CloseCode is the close frame ygo sends the peer: the code on which the provider reconnects and
// the reconnect is admitted again.
func (tokenFenceUnavailable) CloseCode() (int, string) {
	return documentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason
}
