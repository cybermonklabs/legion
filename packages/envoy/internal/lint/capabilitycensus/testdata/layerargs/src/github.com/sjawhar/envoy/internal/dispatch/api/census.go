// Package api stands in for the server's package api in the census's tree of what routeLayers and
// judgeStep hand the calls they make for a route: the forms the census reads a refusal by, a
// routeLayers that hands a row's wrap the route's own handler in place of the handler its loop
// wraps, and a judgeStep that hands a row's judge another receiver than its own and its route's
// judge another step than the one it judges.
package api

import (
	"errors"
	"fmt"
	"net/http"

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
	declareCapabilityJudge("POST /api/v2/layers/layered", (*server).judgeLayered)
}

// routeLayers wraps the route's handler in routeLayerTable's rows, but hands each row's wrap the
// route's own handler, not the handler its loop wraps so far.
func (s *server) routeLayers(route apiRoute) http.HandlerFunc {
	handler := route.Handler
	for i := len(routeLayerTable) - 1; i >= 0; i-- {
		layer := routeLayerTable[i]
		if layer.applies(&route) {
			handler = layer.wrap(s, route, route.Handler)
		}
	}
	return handler
}

// capabilityJudge is a route's judge, which judgeStep runs after the table's judges.
type capabilityJudge func(s *server, step ruleStep) (*ruleAtCall, error)

// judgeStep runs the judge of each row of routeLayerTable that applies to the route on the step it
// judges, but as another server than its own, then the route's judge, on a step it builds in place
// of that one.
func (s *server) judgeStep(route apiRoute, input string, judge capabilityJudge) (*ruleAtCall, error) {
	step := ruleStep{route: &route, input: input}
	for _, layer := range routeLayerTable {
		if !layer.applies(&route) {
			continue
		}
		if err := layer.judge(&server{}, &step); err != nil {
			return nil, err
		}
	}
	return judge(s, ruleStep{route: &route})
}
