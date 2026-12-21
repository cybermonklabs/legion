// Package api stands in for the server's package api in the mappings module: the forms the census
// reads a refusal by, routeLayers and judgeStep, and the two routes of rows.go. writeHandlerError's
// branches plant the mappings the census reads, names or reports.
package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type server struct{}

type apiRoute struct{ Handler http.HandlerFunc }

type apiError struct {
	code    apicode.Code
	message string
}

func (e *apiError) Error() string { return e.message }

func errorf(code apicode.Code, format string, args ...any) *apiError {
	return &apiError{code: code, message: fmt.Sprintf(format, args...)}
}

func refusalPair(r *http.Request, code apicode.Code) (string, int) { return r.Method, code.Status() }

func WriteJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
}

func writeError(w http.ResponseWriter, r *http.Request, code apicode.Code, message string) {
	name, status := refusalPair(r, code)
	WriteJSON(w, status, name+message)
}

func writeErrorAt(w http.ResponseWriter, r *http.Request, code apicode.Code, status int, message string) {
	writeError(w, r, code, message)
}

func writeVersionedError(w http.ResponseWriter, version string, code apicode.Code, status int, message string) {
	WriteJSON(w, status, message)
}

func refuseMissingScope(w http.ResponseWriter, r *http.Request, scope string) {
	writeError(w, r, apicode.OAuthScopeRequired, "this request needs the "+scope+" scope")
}

func (s *server) writeHandlerError(w http.ResponseWriter, r *http.Request, err error) {
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		writeError(w, r, apiErr.code, apiErr.message)
		return
	}
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.NotFound, "no such row")
		return
	}
	switch err {
	case errRowGone:
		writeError(w, r, apicode.IssueClosed, "the row is gone")
		return
	case goneErrors[r.Method]:
		writeError(w, r, apicode.AnchorMissing, "the anchor is gone")
		return
	}
	if _, locked := err.(*rowLockedError); locked {
		writeError(w, r, apicode.PreconditionFailed, "the row is locked")
		return
	}
	if timeout, ok := err.(interface{ Timeout() bool }); ok && timeout.Timeout() {
		writeError(w, r, apicode.ParentContended, "the row is contended")
		return
	}
	if matches(err, errRowRetired) {
		writeError(w, r, apicode.DocumentRetired, "the row is retired")
		return
	}
	if matches(err, retiredErrors[r.Method]) {
		writeError(w, r, apicode.DocSchema, "the row is retired")
		return
	}
	if missingFile(err) {
		writeError(w, r, apicode.TargetNotFound, "no such file")
		return
	}
	writeError(w, r, apicode.InternalError, "internal server error")
}

var handlerErrorWriters = map[string]bool{}

func init() {
	for _, writer := range []any{(*server).writeHandlerError} {
		handlerErrorWriters[fmt.Sprintf("%p", writer)] = true
	}
}

func viewerReads(project string) bool { return access.CredentialCovers(project) }

type ruleAtCall struct {
	code apicode.Code
	rule any
}

func ruleAtCallOf(code apicode.Code, detail string, rule any) *ruleAtCall {
	return &ruleAtCall{code: code, rule: rule}
}

func declareCapabilityJudge(route string, judge any) {}

func init() {
	declareCapabilityJudge("POST /api/v2/maps/main", (*server).judgeMain)
	declareCapabilityJudge("POST /api/v2/maps/unique", (*server).judgeUnique)
	declareCapabilityJudge("POST /api/v2/maps/guarded", (*server).judgeGuarded)
}

func (s *server) routeLayers(route apiRoute) http.HandlerFunc {
	return route.Handler
}

func (s *server) judgeStep(input string) error { return nil }
