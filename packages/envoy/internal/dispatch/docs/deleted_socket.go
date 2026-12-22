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
// reads as "this document was deleted since you opened it": it stops the provider, drops its copy
// of the document and reads the document again, whose answer carries the count the next
// connection takes. That connection keeps every edit its browser saved at a lower count and sends
// none of them. The count rises only in a database an earlier build's delete marked; this build
// raises it for no document. The pinned @hocuspocus/provider 2.15 reconnects on every code but
// 4401, 4403 and 1009, so the page's own stop is what ends the reconnect with the stale count.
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
// anything, so a refusal has nothing to give back. It answers whether it has answered the request.
// What it admits it admits for the socket's lifetime: the answer to the socket's token is the
// admission alone (authorizeSchemaVersion).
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
// The room. A resident room instance that loaded at a lower count than the row's, or that holds an
// update the store never will - one the gate refused, or one ygo logged unobserved - and has not
// closed yet, holds what its browsers typed while the document was deleted, or that update, and
// it is about to close. A page that joined it would be handed that text by the room's first
// frames, and would send it to the room that loads next, whose gate has no count to refuse it by.
// So such an instance is closed here, as a writer that finds it outlived closes it
// (dropOutlivedInstance), and the socket is closed before anything of it is sent, with a code on
// which the provider reconnects (refuseStaleRoom): its reconnect, with the document the page held
// before, is admitted to an instance loaded from the store. This holds for a page that sent no
// count as well, since the room is stale whoever joins it, and the row is read for it only where a
// room is resident.
func (s *Service) admitDeleteFence(w http.ResponseWriter, r *http.Request, room string) (refused bool) {
	query := r.URL.Query()
	carried := query.Has(deleteCountParameter)
	var count int64
	if carried {
		var err error
		count, err = strconv.ParseInt(query.Get(deleteCountParameter), 10, 64)
		if err != nil || count < 0 {
			http.Error(w, deleteCountParameter+" is the document's count of deletes, a whole number from 0", http.StatusBadRequest)
			return true
		}
	}
	if !carried && s.srv.GetDoc(room) == nil {
		return false
	}
	deletes, _, err := readLiveDeletes(r.Context(), s.queryFrom(r.Context()), room)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// The document was deleted, or has gone, since the read of its issue a moment ago.
		http.Error(w, "document not found", http.StatusNotFound)
		return true
	case err != nil:
		http.Error(w, ErrServiceUnavailable.Error(), http.StatusServiceUnavailable)
		return true
	case carried && count < deletes:
		s.refuseDeletedSinceOpened(w, r, room, count, deletes)
		return true
	}
	// The room is asked for through the one door once the row is read (roomOrStale), so what is
	// judged is the room that is resident now. The door closes a stale instance, and the join,
	// which no other reader may take as absent, is refused: ygo would join the instance.
	if _, stale := s.roomOrStale(room, deletes); stale {
		s.refuseStaleRoom(w, r, room, deletes)
		return true
	}
	return false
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
	s.log().Info("dispatch: refuse a document socket whose room is behind the document's deletes or holds an update the store never will; the page connects again to a room loaded from the store",
		"room", room, "deletes", deletes)
	closeRefusedSocket(w, r, documentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason, s.srv.CloseFrameTimeout)
}
