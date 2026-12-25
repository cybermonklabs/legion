// Package api stands in for the server's package api in the inert tree: the forms the census
// reads a refusal by, routeLayers and judgeStep, and one route whose handler and judge run calls
// through func values and interfaces that run nothing a rule reads (inert.go).
package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type server struct{}

type apiRoute struct {
	Handler          http.HandlerFunc
	OAuthAlternative scopeRule
	Authorities      []authorityRule
}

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

func refuseMissingScope(w http.ResponseWriter, r *http.Request, scope string) {
	writeError(w, r, apicode.OAuthScopeRequired, "this request needs the "+scope+" scope")
}

func (s *server) writeHandlerError(w http.ResponseWriter, r *http.Request, err error) {
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		writeError(w, r, apiErr.code, apiErr.message)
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
	declareCapabilityJudge("POST /api/v2/inert/forms", (*server).judgeInertForms)
	declareCapabilityJudge("POST /api/v2/inert/late", (*server).judgeInertLate)
	declareCapabilityJudge("POST /api/v2/inert/installs", (*server).judgeInertInstalls)
	declareCapabilityJudge("POST /api/v2/inert/plain", (*server).judgeInertPlain)
	declareCapabilityJudge("POST /api/v2/inert/audited", (*server).judgeInertAudited)
	declareCapabilityJudge("POST /api/v2/inert/admitted", (*server).judgeInertAdmitted)
	declareCapabilityJudge("POST /api/v2/inert/authorized", (*server).judgeInertAuthorized)
	declareCapabilityJudge("POST /api/v2/inert/unread", (*server).judgeInertUnread)
	declareCapabilityJudge("POST /api/v2/inert/reassigned", (*server).judgeInertReassigned)
}

func (s *server) routeLayers(route apiRoute) http.HandlerFunc {
	return s.gateControllerRule(route, route.Handler)
}

func (s *server) judgeStep(input string) error { return nil }
