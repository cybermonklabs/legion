// Package api stands in for the server's package api in the judgecarry tree of the census's
// corpus: the forms the census reads a refusal by, routeLayers and judgeStep, and the routes whose
// handlers and judges the tree's rows (rows*.go) plant their forms in. Each function a row names
// carries a "// corpus: <kind>/<form>" line; the rest is the tree's frame, where the census reports
// nothing.
package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/carrystore"
	"github.com/sjawhar/envoy/internal/dispatch/carryunits"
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
	var claimed *carryunits.ClaimedError
	if errors.As(err, &claimed) {
		writeError(w, r, apicode.IssueClaimed, err.Error())
		return
	}
	var settled *carrystore.SettledError
	if errors.As(err, &settled) {
		writeError(w, r, apicode.PreconditionFailed, err.Error())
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
	declareCapabilityJudge("POST /api/v2/judgecarry/forms", (*server).judgeForms)
	declareCapabilityJudge("POST /api/v2/judgecarry/callbacks", (*server).judgeCallbacks)
	declareCapabilityJudge("POST /api/v2/judgecarry/results", (*server).judgeResults)
	declareCapabilityJudge("POST /api/v2/judgecarry/helpers", (*server).judgeHelpers)
	declareCapabilityJudge("POST /api/v2/judgecarry/held-atcall", (*server).judgeHeldAtCall)
	declareCapabilityJudge("POST /api/v2/judgecarry/dropped-atcall", (*server).judgeDroppedAtCall)
	declareCapabilityJudge("POST /api/v2/judgecarry/defers", (*server).judgeDefers)
	declareCapabilityJudge("POST /api/v2/judgecarry/contexts", (*server).judgeContexts)
	declareCapabilityJudge("POST /api/v2/judgecarry/shared", (*server).judgeShared)
	declareCapabilityJudge("POST /api/v2/judgecarry/flows", (*server).judgeFlows)
	declareCapabilityJudge("POST /api/v2/judgecarry/notice", (*server).judgeNotice)
}

func (s *server) routeLayers(route apiRoute) http.HandlerFunc {
	return route.Handler
}

func (s *server) judgeStep(input string) error { return nil }
