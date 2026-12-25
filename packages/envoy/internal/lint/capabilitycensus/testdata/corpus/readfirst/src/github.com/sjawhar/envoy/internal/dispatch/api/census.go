// Package api stands in for the server's package api in the readfirst tree of the census's corpus:
// the forms the census reads a refusal by, routeLayers and judgeStep, one covered route whose
// judge refuses nothing, and the routes whose handler hides a row its caller may not read
// (HidesRow), their read check and the keyed layer's answer from a held key (rows_readfirst.go).
// Each function a row names carries a "// corpus: <kind>/<form>" line; the rest is the tree's
// frame, where the census reports nothing.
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

func declareCapabilityJudge(route string, judge any, options ...stepBodyTargetRead) {
	for _, read := range options {
		stepBodyTargets[route] = read
	}
}

func init() {
	declareCapabilityJudge("POST /api/v2/readfirst/frame", (*server).judgeReadFirstFrame)
}

func (s *server) routeLayers(route apiRoute) http.HandlerFunc {
	return route.Handler
}

// judgeStep takes the step's context, so it is declared in capability.go, which imports package
// context.
