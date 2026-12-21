package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/keeper"
)

// errClosed is a package-level refusal.
var errClosed = errorf(apicode.IssueClosed, "the issue is closed")

func (s *server) handleConversion(w http.ResponseWriter, r *http.Request) { s.answerConversion(w, r) }

// answerConversion hands the writer a conversion of errClosed to error, which keeps errClosed.
func (s *server) answerConversion(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, error(errClosed))
}

func loadThing(id string) (string, error) {
	if id == "" {
		return "", errorf(apicode.TargetNotFound, "no thing")
	}
	return id, nil
}

func keptThing(thing string, err error) (string, error) {
	if err != nil {
		return "", err
	}
	return thing, nil
}

func (s *server) handleSpread(w http.ResponseWriter, r *http.Request) { s.answerSpread(w, r) }

// answerSpread hands keptThing loadThing's two results as its arguments.
func (s *server) answerSpread(w http.ResponseWriter, r *http.Request) {
	if _, err := keptThing(loadThing(r.URL.Path)); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) handleSpreadSummary(w http.ResponseWriter, r *http.Request) {
	if err := keeper.Check(r.URL.Path); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

// refusalNamed is err, or the BadPointerError it carries named at the request's address.
func refusalNamed(err error, address string) error {
	var bad *keeper.BadPointerError
	if !errors.As(err, &bad) {
		return err
	}
	if at := bad.NamedAt(address); at != nil {
		bad = at
	}
	return bad
}

func (s *server) handleAsLocal(w http.ResponseWriter, r *http.Request) {
	if err := keeper.Write(r.URL.Path); err != nil {
		s.writeHandlerError(w, r, refusalNamed(err, r.URL.Path))
	}
}

func loadGone(id string) error {
	if id == "" {
		return errorf(apicode.NotFound, "no such item")
	}
	return nil
}

func (s *server) view(f func()) { f() }

func (s *server) handleLiteral(w http.ResponseWriter, r *http.Request) { s.answerLiteral(w, r) }

// answerLiteral hands the writer what a literal it passes view assigns its local.
func (s *server) answerLiteral(w http.ResponseWriter, r *http.Request) {
	var err error
	s.view(func() { err = loadGone(r.URL.Path) })
	if err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) handleLiteralSummary(w http.ResponseWriter, r *http.Request) {
	if err := keeper.Viewed(r.URL.Path); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

// bodyLimit is a route's body bound, with its refusal: tooLarge is written only by the
// package-level limits and by registerLimits, each a package-level refusal.
type bodyLimit struct {
	bytes    int64
	tooLarge *apiError
}

var (
	errJSONTooLarge   = errorf(apicode.RequestTooLarge, "the body is too large")
	errUploadTooLarge = errorf(apicode.CapExceeded, "the upload is too large")
	jsonLimit         = bodyLimit{1 << 20, errJSONTooLarge}
)

func tooLargeOf(upload bool) *apiError {
	if upload {
		return errUploadTooLarge
	}
	return errJSONTooLarge
}

// registerLimits runs at startup, off every route's walk.
func (s *server) registerLimits(upload bool) {
	s.limits = append(s.limits, bodyLimit{bytes: 1 << 25, tooLarge: tooLargeOf(upload)})
}

// readBounded answers the limit's refusal for a body past its bound.
func readBounded(r *http.Request, limit bodyLimit) error {
	if r.ContentLength > limit.bytes {
		return limit.tooLarge
	}
	return nil
}

func (s *server) handleTooLarge(w http.ResponseWriter, r *http.Request) {
	if err := readBounded(r, jsonLimit); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

// conflictError is a refusal writeHandlerError maps to 409 PARENT_STATUS_CONFLICT.
type conflictError struct{ parent string }

func (e *conflictError) Error() string { return "the parent " + e.parent + " conflicts" }

func conflictOf(parent string) *conflictError {
	if parent == "" {
		return nil
	}
	return &conflictError{parent: parent}
}

// statusPlan's conflict is written only by planStatus, with conflictOf's result.
type statusPlan struct {
	steps    []string
	conflict *conflictError
}

func planStatus(parent string) statusPlan {
	return statusPlan{steps: []string{parent}, conflict: conflictOf(parent)}
}

func (s *server) handleConflict(w http.ResponseWriter, r *http.Request) { s.answerConflict(w, r) }

// answerConflict hands the writer the plan's conflict.
func (s *server) answerConflict(w http.ResponseWriter, r *http.Request) {
	plan := planStatus(r.URL.Path)
	if plan.conflict != nil {
		s.writeHandlerError(w, r, plan.conflict)
	}
}

// checkBlock refuses an empty id with the code it is given.
func checkBlock(id string, code apicode.Code) error {
	if id == "" {
		return errorf(code, "no such block")
	}
	return nil
}

// deferred is err as a refusal where it is an apiError, and as a failure otherwise.
func deferred(err error) (refusal, failure error) {
	var refused *apiError
	if errors.As(err, &refused) {
		return err, nil
	}
	return nil, err
}

// replyPlan's refusal is written only by planReply, with deferred's refusal of checkBlock's error.
type replyPlan struct {
	body    string
	refusal error
}

func planReply(id string) (replyPlan, error) {
	plan := replyPlan{body: id}
	if err := checkBlock(id, apicode.BlockGone); err != nil {
		plan.refusal, err = deferred(err)
		return plan, err
	}
	return plan, nil
}

func (s *server) handleReply(w http.ResponseWriter, r *http.Request) { s.answerReply(w, r) }

// answerReply hands the writer the plan's refusal.
func (s *server) answerReply(w http.ResponseWriter, r *http.Request) {
	plan, err := planReply(r.URL.Path)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if plan.refusal != nil {
		s.writeHandlerError(w, r, plan.refusal)
	}
}

// openPlan's refusal is written through its address, a write the census does not read.
type openPlan struct{ refusal error }

func fillOpen(target *error) { *target = errorf(apicode.TargetNotFound, "no such target") }

// handleOpenField hands the writer a field one of whose writes the census does not read.
func (s *server) handleOpenField(w http.ResponseWriter, r *http.Request) {
	var plan openPlan
	fillOpen(&plan.refusal)
	if plan.refusal != nil {
		s.writeHandlerError(w, r, plan.refusal)
	}
}
