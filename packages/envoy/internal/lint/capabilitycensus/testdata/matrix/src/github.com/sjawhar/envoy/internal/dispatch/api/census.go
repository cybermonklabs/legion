// Package api stands in for the server's package api: the forms the census reads a refusal by,
// two routes whose judges reach every rule their handlers run, and the rules the verdict matrix
// holds to a state.
package api

import (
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

func refusalPair(r *http.Request, code apicode.Code) (string, int) { return r.Method, 0 }

func WriteJSON(w http.ResponseWriter, status int, body any) { w.WriteHeader(status) }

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
	writeError(w, r, apicode.IssueClosed, err.Error())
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
	declareCapabilityJudge("POST /api/v2/m/a", (*server).judgeA)
	declareCapabilityJudge("POST /api/v2/m/b", (*server).judgeB)
}

func (s *server) routeLayers(route apiRoute) http.HandlerFunc {
	return s.refuseForeignSession(route.Handler)
}

func (s *server) refuseForeignSession(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := foreignSession(r.Method); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

func (s *server) judgeStep(input string) error { return foreignSession(input) }

func (s *server) handleA(w http.ResponseWriter, r *http.Request) {
	for _, err := range []error{refuseOne(r.Method), refuseTwo(r.Method), refuseThree(r.Method), refuseFive(r.Method), refuseSix(r.Method)} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

func (s *server) handleB(w http.ResponseWriter, r *http.Request) {
	for _, err := range []error{refuseThree(r.Method), refuseFour(r.Method)} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

func (s *server) judgeA(input string) (*ruleAtCall, error) {
	if input == "five" {
		return ruleAtCallOf(apicode.ProjectScope, "named at-call", refuseFive), nil
	}
	if err := refuseOne(input); err != nil {
		return nil, err
	}
	if err := refuseTwo(input); err != nil {
		return nil, err
	}
	if err := refuseThree(input); err != nil {
		return nil, err
	}
	if err := refuseSix(input); err != nil {
		return nil, err
	}
	return nil, nil
}

func (s *server) judgeB(input string) (*ruleAtCall, error) {
	if err := refuseThree(input); err != nil {
		return nil, err
	}
	if err := refuseFour(input); err != nil {
		return nil, err
	}
	return nil, nil
}

func foreignSession(input string) error {
	if input == "foreign" {
		return errorf(apicode.ActorSessionMismatch, "another session's write")
	}
	return nil
}

func refuseOne(input string) error {
	if input == "one" {
		return errorf(apicode.IssueClosed, "one")
	}
	return nil
}

func refuseTwo(input string) error {
	if input == "two" {
		return errorf(apicode.IssueClaimed, "two")
	}
	return nil
}

func refuseThree(input string) error {
	if input == "three" {
		return errorf(apicode.ProjectScope, "three")
	}
	return nil
}

func refuseFour(input string) error {
	if input == "four" {
		return errorf(apicode.IssueClosed, "four")
	}
	return nil
}

func refuseFive(input string) error {
	if input == "five" {
		return errorf(apicode.ProjectScope, "five")
	}
	return nil
}

func refuseSix(input string) error {
	if input == "six" {
		return errorf(apicode.IssueClaimed, "six")
	}
	return nil
}
