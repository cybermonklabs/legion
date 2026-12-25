package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var participantsPool *pgxpool.Pool

var peoplePool *store.Pool

var peopleQueryer store.Queryer

type lostEdit struct {
	project      string
	participants []string
}

func (e *lostEdit) Error() string { return "the edit was lost to a concurrent change" }

func init() {
	for _, writer := range []any{
		(*server).writeLostEdit, (*server).writeShownEdit, (*server).writeUnnamedEdit, (*server).writeHelpedEdit,
		(*server).writeReadingEdit, (*server).writeDeferredEdit, (*server).writePinnedEdit, (*server).writeQuietEdit,
		(*server).writeRenderedEdit, (*server).writeLiteralEdit, (*server).writeRelayedEdit, (*server).writeStoringEdit,
		(*server).writeBeneathEdit, (*server).writeNamingEdit,
		(*server).writeInterfaceTextEdit, (*server).writeConcreteTextEdit, (*server).writePrintedEdit, (*server).writePrintedTextEdit,
	} {
		handlerErrorWriters[fmt.Sprintf("%p", writer)] = true
	}
}

// corpus: writerreads/admitted-reader-beneath-a-writer
func (s *server) writeLostEdit(w http.ResponseWriter, r *http.Request, err error) {
	var lost *lostEdit
	if errors.As(err, &lost) {
		lost = s.shownParticipants(r, lost)
		writeError(w, r, apicode.PreconditionFailed, lost.Error())
		return
	}
	s.writeHandlerError(w, r, err)
}

// corpus+: writerreads/admitted-reader-beneath-a-writer
func (s *server) shownParticipants(r *http.Request, lost *lostEdit) *lostEdit {
	shown := &lostEdit{project: lost.project}
	if !viewerReads(lost.project) {
		return shown
	}
	rows, err := participantsPool.Query(r.Context(), "select login from people where project = $1", lost.project)
	if err != nil {
		return shown
	}
	rows.Close()
	shown.participants = lost.participants
	return shown
}

// corpus+: writerreads/admitted-reader-beneath-a-writer
func (s *server) writeShownEdit(w http.ResponseWriter, r *http.Request, err error) {
	var lost *lostEdit
	if errors.As(err, &lost) {
		lost = s.shownThrough(r, lost)
		writeError(w, r, apicode.PreconditionFailed, lost.Error())
		return
	}
	s.writeReadingEdit(w, r, err)
}

// corpus+: writerreads/admitted-reader-beneath-a-writer
func (s *server) shownThrough(r *http.Request, lost *lostEdit) *lostEdit {
	return s.throughParticipants(r, lost)
}

// corpus+: writerreads/admitted-reader-beneath-a-writer
func (s *server) throughParticipants(r *http.Request, lost *lostEdit) *lostEdit {
	if !viewerReads(lost.project) {
		return &lostEdit{project: lost.project}
	}
	rows, err := participantsPool.Query(r.Context(), "select login from people where project = $1", lost.project)
	if err == nil {
		rows.Close()
	}
	return lost
}

// corpus: writerreads/reader-beneath-a-writer-unnamed
func (s *server) writeUnnamedEdit(w http.ResponseWriter, r *http.Request, err error) {
	var lost *lostEdit
	if errors.As(err, &lost) {
		lost = s.unnamedParticipants(r, lost)
		writeError(w, r, apicode.PreconditionFailed, lost.Error())
		return
	}
	s.writeHandlerError(w, r, err)
}

func (s *server) unnamedParticipants(r *http.Request, lost *lostEdit) *lostEdit {
	rows, err := participantsPool.Query(r.Context(), "select login from people where project = $1", lost.project)
	if err != nil {
		return &lostEdit{project: lost.project}
	}
	rows.Close()
	return lost
}

// corpus: writerreads/reader-beneath-a-helper
func (s *server) writeHelpedEdit(w http.ResponseWriter, r *http.Request, err error) {
	var lost *lostEdit
	if errors.As(err, &lost) {
		lost = s.helpedParticipants(r, lost)
		writeError(w, r, apicode.PreconditionFailed, lost.Error())
		return
	}
	s.writeHandlerError(w, r, err)
}

func (s *server) helpedParticipants(r *http.Request, lost *lostEdit) *lostEdit {
	return s.unnamedParticipants(r, lost)
}

// corpus: writerreads/writer-reads-itself
func (s *server) writeReadingEdit(w http.ResponseWriter, r *http.Request, err error) {
	var lost *lostEdit
	if errors.As(err, &lost) {
		if rows, readErr := participantsPool.Query(r.Context(), "select login from people where project = $1", lost.project); readErr == nil {
			rows.Close()
		}
		writeError(w, r, apicode.PreconditionFailed, lost.Error())
		return
	}
	s.writeHandlerError(w, r, err)
}

// corpus: writerreads/writer-literal-reads
func (s *server) writeDeferredEdit(w http.ResponseWriter, r *http.Request, err error) {
	var lost *lostEdit
	if errors.As(err, &lost) {
		func() {
			if rows, readErr := participantsPool.Query(r.Context(), "select login from people where project = $1", lost.project); readErr == nil {
				rows.Close()
			}
		}()
		writeError(w, r, apicode.PreconditionFailed, lost.Error())
		return
	}
	s.writeHandlerError(w, r, err)
}

func (s *server) writePinnedEdit(w http.ResponseWriter, r *http.Request, err error) {
	var lost *lostEdit
	if errors.As(err, &lost) {
		lost = s.pinnedParticipants(r, lost)
		writeError(w, r, apicode.PreconditionFailed, lost.Error())
		return
	}
	s.writeHandlerError(w, r, err)
}

// corpus: writerreads/reader-pin-changed
func (s *server) pinnedParticipants(r *http.Request, lost *lostEdit) *lostEdit {
	pinned := &lostEdit{project: lost.project}
	if !viewerReads(lost.project) {
		return pinned
	}
	rows, err := participantsPool.Query(r.Context(), "select login from people where project = $1", lost.project)
	if err != nil {
		return pinned
	}
	rows.Close()
	pinned.participants = lost.participants
	return pinned
}

func (s *server) writeQuietEdit(w http.ResponseWriter, r *http.Request, err error) {
	var lost *lostEdit
	if errors.As(err, &lost) {
		lost = s.quietParticipants(lost)
		writeError(w, r, apicode.PreconditionFailed, lost.Error())
		return
	}
	s.writeHandlerError(w, r, err)
}

// corpus: writerreads/entry-unmet
func (s *server) quietParticipants(lost *lostEdit) *lostEdit {
	return &lostEdit{project: lost.project}
}

type recipientAnswer struct {
	http.ResponseWriter
	request *http.Request
}

func (s *server) answerRecipients(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		next(&recipientAnswer{ResponseWriter: w, request: r}, r)
	}
}

// corpus: writerreads/admitted-answer-layer-read-beneath-a-response-helper
func (a *recipientAnswer) writeJSON(status int, body any) {
	if status < 200 || status >= 300 {
		WriteJSON(a.ResponseWriter, status, body)
		return
	}
	if rows, err := participantsPool.Query(a.request.Context(), "select login from recipients"); err == nil {
		rows.Close()
	}
	WriteJSON(a.ResponseWriter, status, body)
}

type renderingLost struct{ project string }

// corpus+: writerreads/writer-renders-a-reading-error
func (e *renderingLost) Error() string {
	rows, err := participantsPool.Query(context.Background(), "select login from people where project = $1", e.project)
	if err == nil {
		rows.Close()
	}
	return "the edit was lost to a concurrent change"
}

// corpus: writerreads/writer-renders-a-reading-error
func (s *server) writeRenderedEdit(w http.ResponseWriter, r *http.Request, err error) {
	var lost *renderingLost
	if errors.As(err, &lost) {
		writeError(w, r, apicode.PreconditionFailed, lost.Error())
		return
	}
	s.writeHandlerError(w, r, err)
}

// corpus: writerreads/admitted-entry-reading-in-its-literal
func (s *server) writeLiteralEdit(w http.ResponseWriter, r *http.Request, err error) {
	var lost *lostEdit
	if errors.As(err, &lost) {
		lost = s.literalParticipants(r, lost)
		writeError(w, r, apicode.PreconditionFailed, lost.Error())
		return
	}
	s.writeHandlerError(w, r, err)
}

// corpus+: writerreads/admitted-entry-reading-in-its-literal
func (s *server) literalParticipants(r *http.Request, lost *lostEdit) *lostEdit {
	if !viewerReads(lost.project) {
		return &lostEdit{project: lost.project}
	}
	read := func() {
		rows, err := participantsPool.Query(r.Context(), "select login from people where project = $1", lost.project)
		if err == nil {
			rows.Close()
		}
	}
	read()
	return lost
}

// corpus+: writerreads/entry-reading-only-beneath-an-entry
func (s *server) writeRelayedEdit(w http.ResponseWriter, r *http.Request, err error) {
	var lost *lostEdit
	if errors.As(err, &lost) {
		lost = s.relayedParticipants(r, lost)
		writeError(w, r, apicode.PreconditionFailed, lost.Error())
		return
	}
	s.writeHandlerError(w, r, err)
}

// corpus: writerreads/entry-reading-only-beneath-an-entry
func (s *server) relayedParticipants(r *http.Request, lost *lostEdit) *lostEdit {
	return s.shownParticipants(r, lost)
}

// corpus+: writerreads/admitted-entry-storing-a-reading-literal
func (s *server) writeStoringEdit(w http.ResponseWriter, r *http.Request, err error) {
	var lost *lostEdit
	if errors.As(err, &lost) {
		lost = s.storedParticipants(r, lost)
		writeError(w, r, apicode.PreconditionFailed, lost.Error())
		return
	}
	s.writeHandlerError(w, r, err)
}

type lostReload struct {
	lost   *lostEdit
	reload func()
}

// corpus: writerreads/admitted-entry-storing-a-reading-literal
func (s *server) storedParticipants(r *http.Request, lost *lostEdit) *lostEdit {
	held := lostReload{lost: lost, reload: func() {
		if rows, err := participantsPool.Query(r.Context(), "select login from people where project = $1", lost.project); err == nil {
			rows.Close()
		}
	}}
	return held.lost
}

// corpus+: writerreads/admitted-reader-beneath-a-pinned-callee
func (s *server) writeBeneathEdit(w http.ResponseWriter, r *http.Request, err error) {
	var lost *lostEdit
	if errors.As(err, &lost) {
		lost = s.keptParticipants(r, lost)
		lost = s.changedParticipants(r, lost)
		lost = s.unpinnedParticipants(r, lost)
		lost = s.overPinnedParticipants(r, lost)
		lost = s.poolParticipants(r, lost)
		writeError(w, r, apicode.PreconditionFailed, lost.Error())
		return
	}
	s.writeHandlerError(w, r, err)
}

// corpus: writerreads/admitted-reader-beneath-a-pinned-callee
func (s *server) keptParticipants(r *http.Request, lost *lostEdit) *lostEdit {
	if !viewerReads(lost.project) || !s.keptNames(r, lost.project) {
		return &lostEdit{project: lost.project}
	}
	return lost
}

// corpus+: writerreads/admitted-reader-beneath-a-pinned-callee
func (s *server) keptNames(r *http.Request, project string) bool {
	found := false
	read := func() {
		if rows, err := participantsPool.Query(r.Context(), "select login from people where project = $1", project); err == nil {
			rows.Close()
			found = true
		}
	}
	read()
	return found
}

// corpus: writerreads/reader-callee-changed
func (s *server) changedParticipants(r *http.Request, lost *lostEdit) *lostEdit {
	if !viewerReads(lost.project) || !s.changedNames(r, lost.project) {
		return &lostEdit{project: lost.project}
	}
	return lost
}

func (s *server) changedNames(r *http.Request, project string) bool {
	rows, err := participantsPool.Query(r.Context(), "select login from people")
	if err != nil {
		return false
	}
	rows.Close()
	return true
}

// corpus: writerreads/reader-callee-unpinned
func (s *server) unpinnedParticipants(r *http.Request, lost *lostEdit) *lostEdit {
	if !viewerReads(lost.project) || !s.unpinnedNames(r, lost.project) {
		return &lostEdit{project: lost.project}
	}
	return lost
}

func (s *server) unpinnedNames(r *http.Request, project string) bool {
	rows, err := participantsPool.Query(r.Context(), "select login from people where project = $1", project)
	if err != nil {
		return false
	}
	rows.Close()
	return true
}

// corpus: writerreads/callee-pin-not-beneath
func (s *server) overPinnedParticipants(r *http.Request, lost *lostEdit) *lostEdit {
	if !viewerReads(lost.project) {
		return &lostEdit{project: lost.project}
	}
	if rows, err := participantsPool.Query(r.Context(), "select login from people where project = $1", lost.project); err == nil {
		rows.Close()
	}
	return lost
}

// corpus: writerreads/admitted-reader-through-the-module-pool
func (s *server) poolParticipants(r *http.Request, lost *lostEdit) *lostEdit {
	if !viewerReads(lost.project) || !s.poolNames(r, lost.project) || !s.queryerNames(r, lost.project) {
		return &lostEdit{project: lost.project}
	}
	return lost
}

// corpus+: writerreads/admitted-reader-through-the-module-pool
func (s *server) poolNames(r *http.Request, project string) bool {
	rows, err := peoplePool.Query(r.Context(), "select login from people where project = $1", project)
	if err != nil {
		return false
	}
	rows.Close()
	return true
}

// corpus+: writerreads/admitted-reader-through-the-module-pool
func (s *server) queryerNames(r *http.Request, project string) bool {
	rows, err := peopleQueryer.Query(r.Context(), "select login from people where project = $1", project)
	if err != nil {
		return false
	}
	rows.Close()
	return true
}

type namingLost struct{ project string }

// corpus+: writerreads/admitted-entry-beneath-an-error-a-writer-renders
func (e *namingLost) Error() string {
	if namedLostPeople(e.project) {
		return "the edit was lost to a concurrent change by a person of its project"
	}
	return "the edit was lost to a concurrent change"
}

// corpus: writerreads/admitted-entry-beneath-an-error-a-writer-renders
func namedLostPeople(project string) bool {
	if !viewerReads(project) {
		return false
	}
	rows, err := participantsPool.Query(context.Background(), "select login from people where project = $1", project)
	if err != nil {
		return false
	}
	rows.Close()
	return true
}

// corpus+: writerreads/admitted-entry-beneath-an-error-a-writer-renders
func (s *server) writeNamingEdit(w http.ResponseWriter, r *http.Request, err error) {
	var lost *namingLost
	if errors.As(err, &lost) {
		writeError(w, r, apicode.PreconditionFailed, lost.Error())
		return
	}
	s.writeHandlerError(w, r, err)
}

type textLost struct{ project string }

// corpus+: writerreads/writer-renders-a-reading-error-through-the-error-interface
// corpus+: writerreads/writer-renders-a-reading-error-through-its-type
func (e *textLost) Error() string {
	rows, err := participantsPool.Query(context.Background(), "select login from people where project = $1", e.project)
	if err == nil {
		rows.Close()
	}
	return "the edit was lost to a concurrent change"
}

// The writer renders the error it is handed through the error interface, err.Error(), whose
// method the census reads no callee of; the error is a textLost, whose Error reads rows.
// corpus: writerreads/writer-renders-a-reading-error-through-the-error-interface
func (s *server) writeInterfaceTextEdit(w http.ResponseWriter, r *http.Request, err error) {
	var lost *textLost
	if errors.As(err, &lost) {
		writeError(w, r, apicode.PreconditionFailed, err.Error())
		return
	}
	s.writeHandlerError(w, r, err)
}

// The same rendering through the error's own type, lost.Error().
// corpus: writerreads/writer-renders-a-reading-error-through-its-type
func (s *server) writeConcreteTextEdit(w http.ResponseWriter, r *http.Request, err error) {
	var lost *textLost
	if errors.As(err, &lost) {
		writeError(w, r, apicode.PreconditionFailed, lost.Error())
		return
	}
	s.writeHandlerError(w, r, err)
}

type printedLost struct{ project string }

// corpus+: writerreads/writer-prints-a-reading-error
// corpus+: writerreads/writer-prints-the-text-of-a-reading-error
func (e *printedLost) Error() string {
	rows, err := participantsPool.Query(context.Background(), "select login from people where project = $1", e.project)
	if err == nil {
		rows.Close()
	}
	return "the edit was lost to a concurrent change"
}

// The writer prints the error, fmt.Sprint(lost), and fmt renders it through its Error, which
// reads rows; the census reads no callee of fmt.Sprint that renders it.
// corpus: writerreads/writer-prints-a-reading-error
func (s *server) writePrintedEdit(w http.ResponseWriter, r *http.Request, err error) {
	var lost *printedLost
	if errors.As(err, &lost) {
		writeError(w, r, apicode.PreconditionFailed, fmt.Sprint(lost))
		return
	}
	s.writeHandlerError(w, r, err)
}

// The writer prints the error's text, fmt.Sprint(lost.Error()), whose Error call it makes itself.
// corpus: writerreads/writer-prints-the-text-of-a-reading-error
func (s *server) writePrintedTextEdit(w http.ResponseWriter, r *http.Request, err error) {
	var lost *printedLost
	if errors.As(err, &lost) {
		writeError(w, r, apicode.PreconditionFailed, fmt.Sprint(lost.Error()))
		return
	}
	s.writeHandlerError(w, r, err)
}
