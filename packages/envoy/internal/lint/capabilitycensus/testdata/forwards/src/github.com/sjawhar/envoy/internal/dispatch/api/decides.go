package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/plantrun"
)

// errRetired and errOutsideSchema are mapped only through the helpers writeHandlerError decides
// through: retiredRefusal, whose result replaces the error (as the server's uploadRefusal does),
// and documentErrorCode, whose results the writer tests.
var (
	errRetired       = errors.New("the row is retired")
	errOutsideSchema = errors.New("the document is outside the schema")
)

func (s *server) retiredRefusal(err error) error {
	if errors.Is(err, errRetired) {
		return &apiError{code: apicode.IssueClosed, message: err.Error()}
	}
	return err
}

func documentErrorCode(err error) (apicode.Code, bool) {
	if errors.Is(err, errOutsideSchema) {
		return apicode.DocSchema, true
	}
	return apicode.InternalError, false
}

func checkRetired(state string) error {
	if state == "retired" {
		return errRetired
	}
	return nil
}

func checkSchema(kind string) error {
	if kind == "" {
		return errOutsideSchema
	}
	return nil
}

// The retired row's refusal is 409 only through retiredRefusal's mapping.
func (s *server) handleRetired(w http.ResponseWriter, r *http.Request) {
	if err := checkRetired(r.Header.Get("State")); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) judgeRetired(input string) (*ruleAtCall, error) { return nil, nil }

// The schema's refusal is 409 only through documentErrorCode's mapping.
func (s *server) handleSchema(w http.ResponseWriter, r *http.Request) {
	if err := checkSchema(r.Method); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) judgeSchema(input string) (*ruleAtCall, error) { return nil, nil }

// The literal's error comes back through plantrun.Twice, which hands its func parameter on to
// plantrun.Run, which calls it: the census follows both into the literal, to checkSchema's 409.
func (s *server) handleRun(w http.ResponseWriter, r *http.Request) {
	if err := plantrun.Twice(func() error { return checkSchema(r.Method) }); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) judgeRun(input string) (*ruleAtCall, error) { return nil, nil }

// plantrun.Validate passes plantrun.Run a literal of its own, whose only error is a sentinel of
// plantrun no writer maps: no refusal, once the census follows the literal through the program.
func (s *server) handleValidate(w http.ResponseWriter, r *http.Request) {
	if err := plantrun.Validate(r.Method); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) judgeValidate(input string) (*ruleAtCall, error) { return nil, nil }
