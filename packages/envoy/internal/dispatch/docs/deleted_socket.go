package docs

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

// documentDeletedCloseCode closes a document websocket whose page carries a lower count of deletes
// than the document's (DOCUMENT_DELETED_CLOSE_CODE in packages/contracts), which the dashboard
// reads as "this document was deleted since you opened it": it stops the provider, drops the
// edits its browser kept of the document and reads the document again, whose answer carries the
// count the next connection takes. The pinned @hocuspocus/provider 2.15 reconnects on every code
// but 4401, 4403 and 1009, so the page's own stop is what ends the reconnect with the stale count.
const documentDeletedCloseCode = contracts.DocumentDeletedCloseCode

// deleteCountParameter is the query parameter of a document socket's URL that carries the count of
// the document's deletes (artifacts.delete_count) the page read with the document's text
// (artifactText.DeleteCount in the API). A page of the build before this one sends none.
const deleteCountParameter = "delete_count"

// admitDeleteCount is the part of a document socket's admission that holds the page's count of the
// document's deletes to the document's own. It runs once the document is found live, before the
// socket takes a place under any cap or loads anything, so a refusal has nothing to give back. A
// request that carries no count is admitted as every request was before the parameter existed, and
// carried is nil. A carried count that is not a whole number from 0 is refused 400. One below the
// row's (readLiveDeletes) is refused with documentDeletedCloseCode before anything of the document
// is sent (refuseDeletedSinceOpened), since the page read the document before a delete that has
// committed since: what the page holds of it, and what it typed while the document was deleted,
// is no longer the document's, and a restore that cleared the mark would leave nothing else to
// refuse it by. A count at the row's, or above it, is the count of a page that read the document
// after the delete, and is admitted: a room that loaded before that delete holds a lower count than
// the socket's, and its own gate refuses what it takes (gateAppend). It answers refused true when
// it has answered the request.
func (s *Service) admitDeleteCount(w http.ResponseWriter, r *http.Request, room string) (carried *int64, refused bool) {
	query := r.URL.Query()
	if !query.Has(deleteCountParameter) {
		return nil, false
	}
	count, err := strconv.ParseInt(query.Get(deleteCountParameter), 10, 64)
	if err != nil || count < 0 {
		http.Error(w, deleteCountParameter+" is the document's count of deletes, a whole number from 0", http.StatusBadRequest)
		return nil, true
	}
	deletes, err := readLiveDeletes(r.Context(), s.queryFrom(r.Context()), room)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// The document was deleted, or has gone, since the read of its issue a moment ago.
		http.Error(w, "document not found", http.StatusNotFound)
		return nil, true
	case err != nil:
		http.Error(w, ErrServiceUnavailable.Error(), http.StatusServiceUnavailable)
		return nil, true
	case count < deletes:
		s.refuseDeletedSinceOpened(w, r, room, count, deletes)
		return nil, true
	}
	return &count, false
}

// refuseDeletedSinceOpened completes the upgrade only to close it with documentDeletedCloseCode
// before anything of the document is sent: a browser reads a close code, never the status of a
// refused upgrade. The refusal is logged to the service's logger (s.log).
func (s *Service) refuseDeletedSinceOpened(w http.ResponseWriter, r *http.Request, room string, carried, deletes int64) {
	s.log().Info("dispatch: refuse a document socket whose page read the document before a delete; the page reads it again",
		"room", room, "carried_deletes", carried, "deletes", deletes)
	closeRefusedSocket(w, r, documentDeletedCloseCode, contracts.DocumentDeletedCloseReason, s.srv.CloseFrameTimeout)
}

// closeSocketBehindRoom closes connection's socket, whose token has just arrived, when the page
// carried a lower count of deletes than its room loaded at, and answers whether it did. The
// admission compared the page's count with the row's before the room was loaded
// (admitDeleteCount), and a delete and its restore that commit between that read and the load,
// which records the row's count then (roomCursor.deletes), leave a socket in the room whose page
// read the document before the delete. Its edits, those its browser kept of the document among
// them, are not to be stored, and the room's gate cannot tell them from any other socket's: the
// socket is closed with documentDeletedCloseCode through the context its admission cancels, as a
// re-check closes one, and answered read-only until it ends, since a close that is on its way
// does not stop the next frame being read. A socket whose page carried no count, or one at or
// above the room's, is left as it is.
func (s *Service) closeSocketBehindRoom(connection *connectionState, room string) bool {
	if connection.deletes == nil {
		return false
	}
	instance := s.instanceOf(s.srv.GetDoc(room))
	if instance == nil || instance.cursor.deletes <= *connection.deletes {
		return false
	}
	s.log().Info("dispatch: close a document socket whose page read the document before a delete the room loaded after; the page reads it again",
		"room", room, "carried_deletes", *connection.deletes, "deletes", instance.cursor.deletes)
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
