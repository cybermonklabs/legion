// Package api stands in for the server's package api in the census's tree of how routeLayers and
// judgeStep leave routeLayerTable's loop: the forms the census reads a refusal by, a routeLayers
// that steps its loop's index in the loop's body, and a judgeStep that recovers a panic, returns
// after a row's judge where that judge lets the step go on, and panics in its loop.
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

// routeLayers wraps the route's handler in routeLayerTable's rows, but steps its index once more in
// its loop's body, so it wraps every other row.
func (s *server) routeLayers(route apiRoute) http.HandlerFunc {
	handler := route.Handler
	for i := len(routeLayerTable) - 1; i >= 0; i-- {
		layer := routeLayerTable[i]
		if layer.applies(&route) {
			handler = layer.wrap(s, route, handler)
		}
		i--
	}
	return handler
}

// capabilityJudge is a route's judge, which judgeStep runs after the table's judges.
type capabilityJudge func(s *server, step ruleStep) (*ruleAtCall, error)

var errUnreadable = errors.New("the step's target is unreadable")

// judgeStep runs the judge of each row of routeLayerTable that applies to the route, then the
// route's judge. It recovers a panic; for an input of "fall" it falls through from a step the judge
// marks into the refusal's case; it returns after a row's judge that marks the step for the layers
// after it, or that reads the step's target only inside the handler, both of which let the step go
// on; and it panics on an input of "panic".
func (s *server) judgeStep(route apiRoute, input string, judge capabilityJudge) (*ruleAtCall, error) {
	defer func() { _ = recover() }()
	step := ruleStep{route: &route, input: input}
	for _, layer := range routeLayerTable {
		if !layer.applies(&route) {
			continue
		}
		judged, err := layer.judge(s, &step)
		switch {
		case err != nil:
			return nil, err
		case judged.marked != nil && input == "fall":
			fallthrough
		case judged.refusal != nil:
			return nil, judged.refusal
		case judged.inputRefusal != nil:
			return nil, judged.inputRefusal
		case judged.unreadable:
			return nil, errUnreadable
		case judged.atCall != nil:
			return judged.atCall, nil
		case judged.marked != nil:
			return nil, nil
		case judged.unreadInHandler:
			return nil, nil
		}
		if input == "panic" {
			panic(input)
		}
	}
	return judge(s, step)
}
