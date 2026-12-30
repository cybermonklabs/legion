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
	"github.com/sjawhar/envoy/internal/dispatch/deleteflag"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const documentDeletedCloseCode = contracts.DocumentDeletedCloseCode

const deleteCountParameter = "delete_count"

const documentAdmissionRevokedCloseCode = contracts.DocumentAdmissionRevokedCloseCode

const earlierPageRefusal = "EARLIER_PAGE_REFUSED: " + EarlierPageRefusedMessage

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
			http.Error(w, "document not found", http.StatusNotFound)
			return 0, true
		case err != nil:
			http.Error(w, ErrServiceUnavailable.Error(), http.StatusServiceUnavailable)
			return 0, true
		}
	}
	countMismatch := count != deletes
	if earlier {
		countMismatch = carried && count < deletes
	}
	if countMismatch && s.safeDeleteHooks.DeleteCountFenceOn() {
		s.refuseSocketDeleteCount(w, r, room, count, deletes)
		return 0, true
	}
	if _, stale := s.roomOrStale(room, deletes); stale {
		s.refuseStaleRoom(w, r, room, deletes)
		return 0, true
	}
	return deletes, false
}

func (s *Service) refuseSocketDeleteCount(w http.ResponseWriter, r *http.Request, room string, carried, deletes int64) {
	s.log().Info("dispatch: refuse a document socket whose delete count does not match; the page reads it again",
		"room", room, "carried_deletes", carried, "deletes", deletes)
	s.closeRefusedSocket(w, r, documentDeletedCloseCode, contracts.DocumentDeletedCloseReason)
}

func (s *Service) refuseStaleRoom(w http.ResponseWriter, r *http.Request, room string, deletes int64) {
	s.log().Info("dispatch: refuse a document socket whose room is behind the document's deletes or holds an update the store never will; the page connects again to a room loaded from the store",
		"room", room, "deletes", deletes)
	s.closeRefusedSocket(w, r, documentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason)
}

type deleteClose struct {
	code   int
	reason string
	why    string
}

func (c deleteClose) Error() string { return "close the document socket: " + c.why }

func (c deleteClose) CloseCode() (int, string) { return c.code, c.reason }

func earlierPageClose(earlierPage, fourTen bool, why string) deleteClose {
	if earlierPage && !fourTen {
		return deleteClose{code: documentAdmissionRevokedCloseCode, reason: contracts.DocumentAdmissionRevokedCloseReason, why: why}
	}
	return deleteClose{code: documentDeletedCloseCode, reason: contracts.DocumentDeletedCloseReason, why: why}
}

func (s *Service) openFlagOffSwitch(ctx context.Context, room string) *safedeletehooks.Switches {
	if s.safeDeleteHooks == nil || s.documentDeleteFile == "" {
		return nil
	}
	flag := deleteflag.Read(s.documentDeleteFile)
	switch flag.String() {
	case "off":
		return s.safeDeleteHooks
	case "on", "invalid":
		return nil
	}
	var project string
	err := s.queryFrom(ctx).QueryRow(ctx, `
		select coalesce(i.project_key, a.project_key, '')
		from artifacts a left join issues i on i.key = a.issue_key
		where a.id = $1
	`, room).Scan(&project)
	if err == nil && !flag.Allows(project) {
		return s.safeDeleteHooks
	}
	return nil
}

func (a *schemaAdmission) skipDeleteCount() bool {
	return a != nil && a.openFlagOff.CountCheckOpenFlagOnly()
}

func allowOpenFlagAppend(ctx context.Context, updates []BrowserUpdate) bool {
	if parked, ok := ctx.Value(parkedWriteAdmissionKey{}).(*schemaAdmission); ok {
		return parked.skipDeleteCount()
	}
	for _, update := range updates {
		if !update.admission.skipDeleteCount() {
			return false
		}
	}
	return true
}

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

func (a *schemaAdmission) closeFor(cause error) {
	if a.cancel != nil {
		a.cancel(cause)
	}
}
