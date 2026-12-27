// Package api stands in for the server's package api where the READ-FIRST rule reads it: the
// routes whose handler hides a row its caller may not read (HidesRow), their handlers and
// workers, the read check and its helpers, and the keyed layer's answer from a held key.
package api

import (
	"context"
	"errors"
	"net/http"
)

type server struct{}

var errMissing = errors.New("missing")

func missingRow(string) error { return errMissing }

// writeHandlerError writes the error its caller hands it.
func (s *server) writeHandlerError(w http.ResponseWriter, r *http.Request, err error) {
	w.WriteHeader(http.StatusNotFound)
}

// isServiceAccount reads whether the request's credential is a service account's.
func isServiceAccount(r *http.Request) bool { return r.Header.Get("Service") != "" }

// requireAuthenticated refuses a request with no credential.
func (s *server) requireAuthenticated(w http.ResponseWriter, r *http.Request) bool {
	return r.Header.Get("Authorization") != ""
}

// requireUUIDPath refuses a path id that is no UUID.
func requireUUIDPath(w http.ResponseWriter, r *http.Request) bool { return r.PathValue("id") != "" }

// requireCallerReads answers whether the caller may read the path's row.
func (s *server) requireCallerReads(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Reads") == "" {
		s.writeHandlerError(w, r, errMissing)
		return false
	}
	return true
}

// loadRow reads the path's row.
func (s *server) loadRow(ctx context.Context, id string) (string, error) {
	if id == "" {
		return "", errMissing
	}
	return id, nil
}

// requireRowV2 refuses a row that is missing.
func (s *server) requireRowV2(w http.ResponseWriter, r *http.Request) bool {
	if _, err := s.loadRow(r.Context(), r.PathValue("id")); err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	return true
}

// requireReadRowV2 reads the caller's right to the row first, and then whether it exists.
func (s *server) requireReadRowV2(w http.ResponseWriter, r *http.Request) bool {
	return s.requireCallerReads(w, r) && s.requireRowV2(w, r)
}

// requireRowThenReadV2 reads whether the row exists before the caller's right to it.
func (s *server) requireRowThenReadV2(w http.ResponseWriter, r *http.Request) bool {
	return s.requireRowV2(w, r) && s.requireCallerReads(w, r)
}

func (s *server) editCommentV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireReadRowV2(w, r) {
		return
	}
	if _, err := s.loadRow(r.Context(), r.PathValue("id")); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) deleteCommentV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireRowThenReadV2(w, r) {
		return
	}
	if _, err := s.loadRow(r.Context(), r.PathValue("id")); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

// putAskStateV2 reads its row with no read check.
func (s *server) putAskStateV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	if _, err := s.loadRow(r.Context(), r.PathValue("id")); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

// requireCommentReads is the read check of /api/v1's comment workers.
func (s *server) requireCommentReads(w http.ResponseWriter, r *http.Request) bool {
	return s.requireCallerReads(w, r)
}

// editComment returns on a refusal whose result the statement before its if took.
func (s *server) editComment(w http.ResponseWriter, r *http.Request) {
	if !requireUUIDPath(w, r) {
		return
	}
	ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	s.editCommentAs(w, r)
}

// editCommentAs is the shared worker of the comment's edit: its read check comes first.
func (s *server) editCommentAs(w http.ResponseWriter, r *http.Request) {
	if !s.requireCommentReads(w, r) {
		return
	}
	if _, err := s.loadRow(r.Context(), r.PathValue("id")); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

// reopenComment returns on a refusal each branch of the if before it took.
func (s *server) reopenComment(w http.ResponseWriter, r *http.Request) {
	var ok bool
	if r.Method == http.MethodPost {
		ok = s.requireAuthenticated(w, r)
	} else {
		ok = requireUUIDPath(w, r)
	}
	if !ok {
		return
	}
	s.reopenCommentAs(w, r)
}

// reopenCommentAs refuses the reopen of a reply before its read check.
func (s *server) reopenCommentAs(w http.ResponseWriter, r *http.Request) {
	comment, err := s.loadRow(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := reopenRefusal(comment); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !s.requireCommentReads(w, r) {
		return
	}
}

// reopenRefusal refuses the reopen of a reply.
func reopenRefusal(comment string) error {
	if comment == "reply" {
		return errors.New("a reply")
	}
	return nil
}

// requireMessageReads is the read check of /api/v1's message workers.
func (s *server) requireMessageReads(w http.ResponseWriter, r *http.Request) bool {
	return s.requireCallerReads(w, r)
}

func (s *server) editMessage(w http.ResponseWriter, r *http.Request) { s.editMessageAs(w, r) }

// editMessageAs refuses a deleted message before its read check.
func (s *server) editMessageAs(w http.ResponseWriter, r *http.Request) {
	if s.messageDeleted(r.Context(), r.PathValue("id")) {
		s.writeHandlerError(w, r, errMissing)
		return
	}
	if !s.requireMessageReads(w, r) {
		return
	}
}

// messageDeleted reads whether the message is deleted.
func (s *server) messageDeleted(ctx context.Context, id string) bool {
	_, err := s.loadRow(ctx, id)
	return err != nil
}

func (s *server) answerAsk(w http.ResponseWriter, r *http.Request) { s.recordAnswer(w, r) }

// editAsk answers what its shared worker wrote, once the worker's read check let the request on.
func (s *server) editAsk(w http.ResponseWriter, r *http.Request) {
	if !requireUUIDPath(w, r) {
		return
	}
	title, ok := s.rewordAsk(w, r)
	if !ok {
		return
	}
	writeAnswer(w, title)
}

// rewordAsk is the shared worker of the ask's edit: its read check comes first.
func (s *server) rewordAsk(w http.ResponseWriter, r *http.Request) (string, bool) {
	if !s.requireCommentReads(w, r) {
		return "", false
	}
	title, err := s.loadRow(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return "", false
	}
	return title, true
}

// handAskOn answers a service account before its read check, with no refusal.
func (s *server) handAskOn(w http.ResponseWriter, r *http.Request) {
	if isServiceAccount(r) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !s.requireCommentReads(w, r) {
		return
	}
}

// declineAsk takes its check's branch for a service account, which no refusal answers.
func (s *server) declineAsk(w http.ResponseWriter, r *http.Request) {
	if isServiceAccount(r) || !s.requireCommentReads(w, r) {
		return
	}
}

// retractCheck answers what its worker wrote, once the worker's own call of the read check let the
// request on.
func (s *server) retractCheck(w http.ResponseWriter, r *http.Request) {
	if !requireUUIDPath(w, r) {
		return
	}
	title, ok := s.retractCheckAs(w, r)
	if !ok {
		return
	}
	writeAnswer(w, title)
}

// retractCheckAs calls the read check itself before it reads the row.
func (s *server) retractCheckAs(w http.ResponseWriter, r *http.Request) (string, bool) {
	if !s.requireCallerReads(w, r) {
		return "", false
	}
	title, err := s.loadRow(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return "", false
	}
	return title, true
}

// writeAnswer writes a success answer.
func writeAnswer(w http.ResponseWriter, title string) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(title))
}

// recordAnswer refuses a closed ask before its read check.
func (s *server) recordAnswer(w http.ResponseWriter, r *http.Request) {
	if s.askClosed(r.Context(), r.PathValue("id")) {
		s.writeHandlerError(w, r, errors.New("closed"))
		return
	}
	if !s.requireCommentReads(w, r) {
		return
	}
}

// askClosed reads whether the ask is closed.
func (s *server) askClosed(ctx context.Context, id string) bool {
	state, _ := s.loadRow(ctx, id)
	return state == "closed"
}

func (s *server) retractCheckResult(w http.ResponseWriter, r *http.Request) {
	s.retractCheckResultAs(w, r)
}

// retractCheckResultAs refuses a retracted result before its read check.
func (s *server) retractCheckResultAs(w http.ResponseWriter, r *http.Request) {
	if state, _ := s.loadRow(r.Context(), r.PathValue("id")); state == "retracted" {
		s.writeHandlerError(w, r, errors.New("retracted"))
		return
	}
	if !s.requireCommentReads(w, r) {
		return
	}
}

// keyedRoute is the keyed layer's reading of a route: readsRow is its read check.
type keyedRoute struct {
	readsRow func(w http.ResponseWriter, r *http.Request) bool
}

type keyState int

const (
	keyReused keyState = iota
	keyRecovered
	keyAnswered
	keyExpired
)

// keyedRouteOf is the keyed layer's reading of a route that sets HidesRow.
func (s *server) keyedRouteOf() keyedRoute {
	return keyedRoute{readsRow: func(w http.ResponseWriter, r *http.Request) bool { return s.requireCallerReads(w, r) }}
}

// answerHeldKey answers a request whose key another holds: from the key's own record before its
// read check (KEY_REUSED, a kept refusal made before the check, a key whose request runs on), and
// the replays of a recovered key and of a kept answer after it. A recovered key's replay planted
// ahead of the check is reported.
func (s *server) answerHeldKey(w http.ResponseWriter, r *http.Request, held heldRequestKey, state keyState, route keyedRoute) bool {
	switch {
	case state == keyReused:
		s.refuseKeyed(w, r)
		return true
	case state == keyAnswered && held.answeredBeforeReadCheck:
		s.replayAnswer(w, r)
		return true
	case state == keyRecovered && r.Header.Get("Early") != "":
		s.replayAnswer(w, r)
		return true
	case state == keyExpired:
		return false
	}
	if route.readsRow != nil && !route.readsRow(w, r) {
		return true
	}
	switch state {
	case keyRecovered, keyAnswered:
		s.replayAnswer(w, r)
	}
	return true
}

// replayAnswer writes a kept answer again.
func (s *server) replayAnswer(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}

// refuseKeyed refuses a reused key.
func (s *server) refuseKeyed(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, errors.New("KEY_REUSED"))
}

// heldRequestKey is a kept answer: answeredBeforeReadCheck is whether it was made before the
// route's read check passed.
type heldRequestKey struct{ answeredBeforeReadCheck bool }

// editAskV2 skips its read check for a service account.
func (s *server) editAskV2(w http.ResponseWriter, r *http.Request) {
	if !isServiceAccount(r) && !s.requireReadRowV2(w, r) {
		return
	}
	if _, err := s.loadRow(r.Context(), r.PathValue("id")); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) resolveAsk(w http.ResponseWriter, r *http.Request) {
	if !s.requireCallerReads(w, r) {
		return
	}
	if isServiceAccount(r) {
		s.recordResolution(w, r)
	}
}

func (s *server) putResolvedAskState(w http.ResponseWriter, r *http.Request) {
	if !s.requireCallerReads(w, r) {
		return
	}
	s.recordResolution(w, r)
}

func (s *server) recordResolution(w http.ResponseWriter, r *http.Request) {
	if s.askClosed(r.Context(), r.PathValue("id")) {
		s.writeHandlerError(w, r, errMissing)
		return
	}
	if !s.requireCommentReads(w, r) {
		return
	}
}

func (s *server) resolveAskCorrectly(w http.ResponseWriter, r *http.Request) {
	if !s.requireCallerReads(w, r) {
		return
	}
	s.editCommentAs(w, r)
	s.retractCheckAs(w, r)
	s.requireRowV2(w, r)
	s.lockedRowForCorrection(w, r, nil)
}

func (s *server) deleteMessageV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireRowThenReadV2(w, r) {
		return
	}
}

func (s *server) resolveAskWithoutWorkerCheck(w http.ResponseWriter, r *http.Request) {
	if !s.requireCallerReads(w, r) {
		return
	}
	s.recordWithoutCheck(w, r)
}

func (s *server) recordWithoutCheck(w http.ResponseWriter, r *http.Request) {
	s.loadRow(r.Context(), r.PathValue("id"))
}

func (s *server) resolveAskThroughWorker(w http.ResponseWriter, r *http.Request) {
	s.recordResolutionChain(w, r)
}

func (s *server) recordResolutionChain(w http.ResponseWriter, r *http.Request) {
	if !s.requireCallerReads(w, r) {
		return
	}
	s.recordResolution(w, r)
	if isServiceAccount(r) {
		s.recordResolutionChain(w, r)
	}
}

type queryer interface {
	Query(ctx context.Context, sql string, args ...any) (any, error)
}

var rowReader queryer

func (s *server) lockedRowForCorrection(w http.ResponseWriter, r *http.Request, q queryer) {
	s.loadRow(r.Context(), r.PathValue("id"))
}

func (s *server) resolveAskBeforeReadCheck(w http.ResponseWriter, r *http.Request) {
	s.lockedRowForCorrection(w, r, nil)
	if !s.requireCallerReads(w, r) {
		return
	}
}

func (s *server) rowRequest(r *http.Request) *http.Request {
	rowReader.Query(r.Context(), "select id from asks where id = $1", r.PathValue("id"))
	return r
}

func (s *server) plainRequest(r *http.Request) *http.Request {
	s.loadRow(r.Context(), r.PathValue("id"))
	return r
}

func (s *server) resolveAskInCheckPlain(w http.ResponseWriter, r *http.Request) {
	if !s.requireCallerReads(w, s.plainRequest(r)) {
		return
	}
}

func (s *server) resolveAskInCheck(w http.ResponseWriter, r *http.Request) {
	if !s.requireCallerReads(w, s.rowRequest(r)) {
		return
	}
}

func (s *server) resolveAskInCheckLiteral(w http.ResponseWriter, r *http.Request) {
	if !s.requireCallerReads(w, func() *http.Request {
		rowReader.Query(r.Context(), "select id from asks where id = $1", r.PathValue("id"))
		return r
	}()) {
		return
	}
}

func (s *server) requireRowRequestReads(w http.ResponseWriter, r *http.Request) bool {
	return s.requireCallerReads(w, s.rowRequest(r))
}

func (s *server) resolveAskInHelperCheck(w http.ResponseWriter, r *http.Request) {
	if !s.requireRowRequestReads(w, r) {
		return
	}
}

func (s *server) requireServiceAccountReads(w http.ResponseWriter, r *http.Request) bool {
	return isServiceAccount(r) && s.requireCallerReads(w, r)
}

func (s *server) resolveAskInGuardedHelper(w http.ResponseWriter, r *http.Request) {
	if !s.requireServiceAccountReads(w, r) {
		return
	}
}

func (s *server) requireIdentifiedReads(w http.ResponseWriter, r *http.Request) bool {
	ok := requireUUIDPath(w, r)
	return ok && s.requireAuthenticated(w, r) && s.requireCallerReads(w, r)
}

func (s *server) resolveAskInRefusingHelper(w http.ResponseWriter, r *http.Request) {
	if !s.requireIdentifiedReads(w, r) {
		return
	}
}
