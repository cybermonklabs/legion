package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The error writers' mappings. Each writer route's handler hands refuseForeign's refusal, which
// its judge reaches, to a forwarding writer of its own; each writer is a row, whose one branch
// before writeHandlerError plants its form.

// refuseForeign refuses a write that names another project.
func refuseForeign(project string) error {
	if project == "foreign" {
		return errorf(apicode.ProjectScope, "the write names another project")
	}
	return nil
}

// rowGoneError is a row another write removed.
type rowGoneError struct{ key string }

func (e *rowGoneError) Error() string { return "the row " + e.key + " is gone" }

func (s *server) handleAdmitted(w http.ResponseWriter, r *http.Request) {
	if err := refuseForeign(r.Header.Get("Project")); err != nil {
		s.writeAdmittedError(w, r, err)
	}
}

func (s *server) judgeAdmitted(input string) (*ruleAtCall, error) {
	if err := refuseForeign(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// It maps *apiError, whose code the refusal's maker holds.
// corpus: mapping/admitted
func (s *server) writeAdmittedError(w http.ResponseWriter, r *http.Request, err error) {
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		writeError(w, r, apiErr.code, apiErr.message)
		return
	}
	s.writeHandlerError(w, r, err)
}

func (s *server) handleThirdHelper(w http.ResponseWriter, r *http.Request) {
	if err := refuseForeign(r.Header.Get("Project")); err != nil {
		s.writeThirdHelperError(w, r, err)
	}
}

func (s *server) judgeThirdHelper(input string) (*ruleAtCall, error) {
	if err := refuseForeign(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// Its test is behind three helper calls; the third helper's errors.As is past the census's depth.
// corpus: mapping/third-helper
func (s *server) writeThirdHelperError(w http.ResponseWriter, r *http.Request, err error) {
	if rowGone(err) {
		writeError(w, r, apicode.IssueClosed, "the row is gone")
		return
	}
	s.writeHandlerError(w, r, err)
}

func rowGone(err error) bool { return rowGoneWrapped(err) }

func rowGoneWrapped(err error) bool { return rowGoneTyped(err) }

func rowGoneTyped(err error) bool {
	var gone *rowGoneError
	return errors.As(err, &gone)
}

func (s *server) handleInterfaceHelper(w http.ResponseWriter, r *http.Request) {
	if err := refuseForeign(r.Header.Get("Project")); err != nil {
		s.writeInterfaceHelperError(w, r, err)
	}
}

func (s *server) judgeInterfaceHelper(input string) (*ruleAtCall, error) {
	if err := refuseForeign(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// rowKind tells what an error says of a row.
type rowKind interface{ gone(err error) bool }

// rowKindOfType reads it off the error's type.
type rowKindOfType struct{}

func (rowKindOfType) gone(err error) bool {
	var gone *rowGoneError
	return errors.As(err, &gone)
}

// Its test is a call of an interface method.
// corpus: mapping/interface-helper
func (s *server) writeInterfaceHelperError(w http.ResponseWriter, r *http.Request, err error) {
	var kinds rowKind = rowKindOfType{}
	if kinds.gone(err) {
		writeError(w, r, apicode.IssueClosed, "the row is gone")
		return
	}
	s.writeHandlerError(w, r, err)
}

func (s *server) handleBranchUnreadable(w http.ResponseWriter, r *http.Request) {
	if err := refuseForeign(r.Header.Get("Project")); err != nil {
		s.writeBranchUnreadableError(w, r, err)
	}
}

func (s *server) judgeBranchUnreadable(input string) (*ruleAtCall, error) {
	if err := refuseForeign(input); err != nil {
		return nil, err
	}
	return nil, nil
}

var errRowGone = errors.New("the row is gone")

// goneErrors is the error each method answers a removed row with.
var goneErrors = map[string]error{http.MethodPost: errRowGone}

// Its test compares the error with a local read from a map, no error the census can name.
// corpus: mapping/branch-unreadable
func (s *server) writeBranchUnreadableError(w http.ResponseWriter, r *http.Request, err error) {
	gone := goneErrors[r.Method]
	if errors.Is(err, gone) {
		writeError(w, r, apicode.IssueClosed, "the row is gone")
		return
	}
	s.writeHandlerError(w, r, err)
}

func (s *server) handleOutOfModuleUnnamed(w http.ResponseWriter, r *http.Request) {
	if err := refuseForeign(r.Header.Get("Project")); err != nil {
		s.writeOutOfModuleUnnamedError(w, r, err)
	}
}

func (s *server) judgeOutOfModuleUnnamed(input string) (*ruleAtCall, error) {
	if err := refuseForeign(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// It maps encoding/json's *SyntaxError to a 4xx, and no census table names that mapping.
// corpus: mapping/out-of-module-unnamed
func (s *server) writeOutOfModuleUnnamedError(w http.ResponseWriter, r *http.Request, err error) {
	var syntax *json.SyntaxError
	if errors.As(err, &syntax) {
		writeError(w, r, apicode.InvalidBody, "the body is no JSON")
		return
	}
	s.writeHandlerError(w, r, err)
}

func (s *server) handleOutOfModuleNamed(w http.ResponseWriter, r *http.Request) {
	if err := refuseForeign(r.Header.Get("Project")); err != nil {
		s.writeOutOfModuleNamedError(w, r, err)
	}
}

func (s *server) judgeOutOfModuleNamed(input string) (*ruleAtCall, error) {
	if err := refuseForeign(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// It maps net/http's *MaxBytesError to a 4xx, and the census table names that mapping.
// corpus: mapping/admitted-out-of-module-named
func (s *server) writeOutOfModuleNamedError(w http.ResponseWriter, r *http.Request, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeError(w, r, apicode.RequestTooLarge, "the body runs past the route's limit")
		return
	}
	s.writeHandlerError(w, r, err)
}
