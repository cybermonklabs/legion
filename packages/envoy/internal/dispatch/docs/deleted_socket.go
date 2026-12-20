package docs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// documentDeletedCloseCode closes a document websocket of a page with the document-delete
// capability whose count of deletes is not the document's (DOCUMENT_DELETED_CLOSE_CODE in
// packages/contracts): at its admission, at its token and where a delete closes its room. The
// dashboard reads it as "this document was deleted since you opened it": it stops the provider,
// drops its copy of the document and reads the document again, whose answer carries the count the
// next connection takes. That connection keeps every edit its browser saved at a lower count and
// sends none of them. The pinned @hocuspocus/provider 2.15 reconnects on every code but 4401, 4403
// and 1009, so the page's own stop is what ends the reconnect with the stale count. An earlier
// page destroys its editor on this code, with the input it has not read, so it is never closed
// with it (earlierPageClose).
const documentDeletedCloseCode = contracts.DocumentDeletedCloseCode

// deleteCountParameter is the query parameter of a document socket's URL that carries the count of
// the document's deletes (artifact_deletions.delete_count) the page read with the document's text
// (artifactText.DeleteCount in the API). A page of legion-envoy-v37.0.0 or before sends none.
const deleteCountParameter = "delete_count"

// documentAdmissionRevokedCloseCode closes a document websocket the server will not let join the
// room that is resident for its document (DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE in
// packages/contracts): the provider reconnects on it, and the reconnect is admitted again.
const documentAdmissionRevokedCloseCode = contracts.DocumentAdmissionRevokedCloseCode

// earlierPageRefusal is the plain-text body of the 409 that refuses an earlier page's document
// socket, before its upgrade, to a document deleted since that page could have read it.
const earlierPageRefusal = "EARLIER_PAGE_REFUSED: " + EarlierPageRefusedMessage

// refuseEarlierPage is the part of an earlier page's document socket admission that comes before
// the read of the document's issue: such a page cannot read a delete (webcaps), so a document
// deleted at least once, whatever its mark reads now, refuses its upgrade 409 EARLIER_PAGE_REFUSED,
// on which a page of legion-envoy-v37.0.0 keeps its editor and its saved rows and stays offline. A
// browser's WebSocket reads no status of a refused upgrade, so its provider retries as on any
// refused upgrade. It answers the document's count of deletes, which the rest of the admission
// holds the socket to, and whether it has answered the request. A room id that names no document
// is left to the issue's read, which refuses it 404.
func (s *Service) refuseEarlierPage(w http.ResponseWriter, r *http.Request, room string) (deletes int64, refused bool) {
	deletes, _, err := readDeletes(r.Context(), s.queryFrom(r.Context()), room)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return 0, false
	case err != nil:
		http.Error(w, ErrServiceUnavailable.Error(), http.StatusServiceUnavailable)
		return 0, true
	case deletes > 0 && s.safeDeleteHooks.CapabilityCheckOn():
		s.log().Info("dispatch: refuse an earlier page's document socket to a document deleted since; the page stays offline with its editor",
			"room", room, "deletes", deletes)
		http.Error(w, earlierPageRefusal, http.StatusConflict)
		return 0, true
	}
	return deletes, false
}

// readDeletes reads from q, in one statement, how many times the document artifactID has been
// deleted (artifact_deletions.delete_count, 0 for a document with no row there) and whether it is
// marked deleted now: an error where artifactID names no document. An earlier page's admission
// reads the count whatever the mark (refuseEarlierPage); every other reader holds the document to
// live (readLiveDeletes).
func readDeletes(ctx context.Context, q store.Queryer, artifactID string) (deletes int64, marked bool, err error) {
	if err := q.QueryRow(ctx, `
		select coalesce(d.delete_count, 0), d.deleted_at is not null
		from artifacts a left join artifact_deletions d on d.artifact_id = a.id
		where a.id = $1 and a.kind = 'doc'
	`, artifactID).Scan(&deletes, &marked); err != nil {
		return 0, false, fmt.Errorf("read the document's count of deletes: %w", err)
	}
	return deletes, marked, nil
}

// admitDeleteFence is the part of a document socket's admission that holds the socket to the
// document's count of deletes (artifact_deletions.delete_count): the page's, and the room's it would join.
// It runs once the document is found live, before the socket takes a place under any cap or loads
// anything, so a refusal has nothing to give back. It answers the count it held the socket to,
// which the socket's token step reads against the document's again (authorizeSchemaVersion), and
// whether it has answered the request.
//
// A writer takes part only while its count equals the row's current count, and one with a lower
// count is stale: it is dropped or closed, and never synced with. Two writers meet here.
//
// The page. A page with the document-delete capability is held to the count it carries, and to 0
// where it carries none: a page whose read of the text answered no count read it from a server
// before the count, and must read the text again before it writes. A carried count that is not a
// whole number from 0 is refused 400. One below the row's (readLiveDeletes) is refused with
// documentDeletedCloseCode before anything of the document is sent (refuseDeletedSinceOpened),
// since the page read the document before a delete that has committed since: what the page holds
// of it, and what it typed while the document was deleted, is no longer the document's, and a
// restore that cleared the mark would leave nothing else to refuse it by. A count at the row's, or
// above it, is the count of a page that read the document after the delete. An earlier page is held
// to earlierDeletes, the count refuseEarlierPage read before the document's issue, which is 0 while
// the capability check is on; an earlier page that carries a count is held to it too.
//
// The room. A resident room instance that loaded at a lower count than the row's, or that holds an
// update the store never will - one the gate refused, or one ygo logged unobserved - and has not
// closed yet, holds what its browsers typed while the document was deleted, or that update, and
// it is about to close. A page that joined it would be handed that text by the room's first
// frames, and would send it to the room that loads next, whose gate has no count to refuse it by.
// So such an instance is closed here, as a writer that finds it outlived closes it
// (dropOutlivedInstance), and the socket is closed before anything of it is sent, with a code on
// which the provider reconnects (refuseStaleRoom): its reconnect, with the document the page held
// before, is admitted to an instance loaded from the store. This holds for every page, since the
// room is stale whoever joins it.
func (s *Service) admitDeleteFence(w http.ResponseWriter, r *http.Request, query url.Values, room string, earlier bool, earlierDeletes int64) (deletes int64, refused bool) {
	carried := query.Has(deleteCountParameter)
	var count int64
	if carried {
		var err error
		count, err = strconv.ParseInt(query.Get(deleteCountParameter), 10, 64)
		if err != nil || count < 0 {
			http.Error(w, deleteCountParameter+" is the document's count of deletes, a whole number from 0", http.StatusBadRequest)
			return 0, true
		}
	}
	deletes = earlierDeletes
	if !earlier {
		var err error
		deletes, err = readLiveDeletes(r.Context(), s.queryFrom(r.Context()), room)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			// The document was deleted, or has gone, since the read of its issue a moment ago.
			http.Error(w, "document not found", http.StatusNotFound)
			return 0, true
		case err != nil:
			http.Error(w, ErrServiceUnavailable.Error(), http.StatusServiceUnavailable)
			return 0, true
		}
	}
	if (carried || !earlier) && count < deletes && s.safeDeleteHooks.DeleteCountFenceOn() {
		s.refuseDeletedSinceOpened(w, r, room, count, deletes)
		return 0, true
	}
	// The room is asked for through the one door once the row is read (roomOrStale), so what is
	// judged is the room that is resident now. The door closes a stale instance, and the join,
	// which no other reader may take as absent, is refused: ygo would join the instance.
	if _, stale := s.roomOrStale(room, deletes); stale {
		s.refuseStaleRoom(w, r, room, deletes)
		return 0, true
	}
	return deletes, false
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

// deleteClose is the cause a document socket's context is cancelled with when its document was
// deleted since its admission: at its token step (countClose) and where the delete closes its room
// (closeDeletedRoomSockets). ygo reads CloseCode off the cause and sends the page that close frame
// before it closes the socket; the socket's end lets nothing else out from the cancel on
// (socket_end.go).
type deleteClose struct {
	code   int
	reason string
	why    string
}

func (c deleteClose) Error() string { return "close the document socket: " + c.why }

func (c deleteClose) CloseCode() (int, string) { return c.code, c.reason }

// earlierPageClose is the close of a socket a delete reached: documentDeletedCloseCode for a page
// with the document-delete capability, on which it opens a fresh copy of the document, and
// documentAdmissionRevokedCloseCode for an earlier page, on which it keeps its editor and its typing
// and reconnects, to be refused at its upgrade (refuseEarlierPage). fourTen closes an earlier page
// with documentDeletedCloseCode too, as only a test asks (safedeletehooks.EarlierPageClose4410).
func earlierPageClose(earlierPage, fourTen bool, why string) deleteClose {
	if earlierPage && !fourTen {
		return deleteClose{code: documentAdmissionRevokedCloseCode, reason: contracts.DocumentAdmissionRevokedCloseReason, why: why}
	}
	return deleteClose{code: documentDeletedCloseCode, reason: contracts.DocumentDeletedCloseReason, why: why}
}

// countClose is the close the token step gives a socket whose document's count of deletes, read
// again as deletes with err (readLiveDeletes), is not the count its admission held it to
// (admitDeleteFence), nil while it is. A document deleted, or gone, since is read as an error, and
// closes the socket as a moved count does. A read that failed closes it with
// documentAdmissionRevokedCloseCode whatever its page, on which the page reconnects and the
// reconnect's admission reads the count again.
func (a *schemaAdmission) countClose(deletes int64, err error) error {
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return earlierPageClose(a.earlierPage, false, "the document has been deleted since the socket's admission")
	case err != nil:
		return deleteClose{code: documentAdmissionRevokedCloseCode, reason: contracts.DocumentAdmissionRevokedCloseReason, why: err.Error()}
	case deletes != a.deletes:
		return earlierPageClose(a.earlierPage, false, fmt.Sprintf("the document's count of deletes is %d, and the socket was admitted at %d", deletes, a.deletes))
	}
	return nil
}

// closeFor closes the admission's socket with cause, the first close's cause standing.
func (a *schemaAdmission) closeFor(cause error) {
	if a.cancel != nil {
		a.cancel(cause)
	}
}
