// Package api stands in for the server's package api in the census's tree of what routeLayers and
// judgeStep do outside routeLayerTable's loop and in it: the forms the census reads a refusal by, a
// routeLayers whose loop starts at the table's second row from the end and that wraps the route's
// handler in a layer more after the loop, and a judgeStep whose loop skips a row on a parameter
// before the row's applies guard, hands the guard another route and the row's judge another step,
// and leaves on a parameter after the row's judge, and that calls, besides the loop's applies and
// judge and the route's judge, functions JudgeStepCalls names, a predicate it does not, and func
// values that name no declared function.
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

// routeLayers wraps the route's handler in routeLayerTable's rows but the last, then in a layer
// more by an assignment, and in another in its return.
func (s *server) routeLayers(route apiRoute) http.HandlerFunc {
	handler := route.Handler
	for i := len(routeLayerTable) - 2; i >= 0; i-- {
		layer := routeLayerTable[i]
		if layer.applies(&route) {
			handler = layer.wrap(s, route, handler)
		}
	}
	handler = s.refuseNewThing(handler)
	return s.varyOnNewThing(handler)
}

func (s *server) refuseNewThing(next http.HandlerFunc) http.HandlerFunc { return next }

func (s *server) varyOnNewThing(next http.HandlerFunc) http.HandlerFunc { return next }

// capabilityJudge is a route's judge, which judgeStep runs after the table's judges.
type capabilityJudge func(s *server, input string) (*ruleAtCall, error)

var errFailed = errors.New("the check failed")

func deniedStep(err error) *ruleAtCall { return nil }

// shortcutRefusal is a predicate no row of routeLayerTable runs.
func shortcutRefusal(input string) error { return nil }

// bypassStep is a verdict JudgeStepCalls does not name.
func bypassStep(err error) *ruleAtCall { return nil }

func (s *server) refuseShortcut(err error) (*ruleAtCall, error) { return deniedStep(err), nil }

// judgeStep runs the judge of each row of routeLayerTable that applies to the route, then the
// route's judge, whose answer it carries; for an input of "skip" its loop judges no row, and for
// one of "allowed" the first row alone. Its loop's guard tests a route it builds, and the row's
// judge judges a step it builds, not the route and the step it judges. refused, a literal, calls
// errors.Is, fmt.Errorf and deniedStep, which JudgeStepCalls names; inputRefused, a literal bound
// to a name the list once held, calls bypassStep, which it does not. Outside the loop judgeStep
// runs a row's judge of its own, calls shortcutRefusal, and calls a local named refused that holds
// a method value.
func (s *server) judgeStep(route apiRoute, input string, judge capabilityJudge) (*ruleAtCall, error) {
	refused := func(err error) (*ruleAtCall, error) {
		if errors.Is(err, errFailed) {
			return nil, fmt.Errorf("the check of %s: %w", input, err)
		}
		return deniedStep(err), nil
	}
	inputRefused := func(err error) (*ruleAtCall, error) { return bypassStep(err), nil }
	step := ruleStep{route: &route, input: input}
	for _, layer := range routeLayerTable {
		if input == "skip" {
			continue
		}
		if !layer.applies(&apiRoute{}) {
			continue
		}
		if err := layer.judge(s, &ruleStep{route: &route}); err != nil {
			return refused(err)
		}
		if input == "allowed" {
			return nil, nil
		}
	}
	first := routeLayerTable[0]
	if err := first.judge(s, &step); err != nil {
		return refused(err)
	}
	if err := shortcutRefusal(input); err != nil {
		return refused(err)
	}
	if input == "" {
		refused := s.refuseShortcut
		return refused(errFailed)
	}
	if input == "body" {
		return inputRefused(errFailed)
	}
	atCall, err := judge(s, input)
	switch {
	case err != nil:
		return nil, err
	case atCall != nil:
		return atCall, nil
	}
	return nil, nil
}
