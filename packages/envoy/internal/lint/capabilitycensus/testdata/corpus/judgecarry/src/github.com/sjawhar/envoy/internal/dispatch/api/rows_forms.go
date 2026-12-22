package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// errStepUnplanned is a helper's own answer that the step plans nothing it can judge.
var errStepUnplanned = errors.New("the step plans nothing")

// errRowGone is a predicate's answer that the row it reads is gone.
var errRowGone = errors.New("the row is gone")

func (s *server) handleForms(w http.ResponseWriter, r *http.Request) {
	_, blankErr := blankRefusal(r.Method)
	_, countErr := nextStatementRefusal(r.Method)
	_, planErr := planSharedMove(r.Method)
	for _, err := range []error{
		blankErr,
		unboundRefusal(r.Method),
		unnamedRefusal(r.Method),
		unwrappedRefusal(r.Method),
		oneDownRefusal(r.Method),
		goneRefusal(r.Method),
		draftRefusal(r.Method),
		capturedRefusal(r.Method),
		returnedRefusal(r.Method),
		ifInitRefusal(r.Method),
		countErr,
		orCondRefusal(r.Method),
		wrappedRefusal(r.Method),
		planErr,
		laterPlanMove(r.Method),
	} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

func (s *server) judgeForms(input string) (*ruleAtCall, error) {
	if err := blankJudged(input); err != nil {
		return nil, err
	}
	if err := unboundJudged(input); err != nil {
		return nil, err
	}
	if err := unnamedJudged(input); err != nil {
		return nil, err
	}
	if err := unwrappedJudged(input); err != nil {
		return nil, err
	}
	if err := oneDownJudged(input); err != nil {
		return nil, err
	}
	if err := goneJudged(input); err != nil {
		return nil, err
	}
	if err := draftJudged(input); err != nil {
		return nil, err
	}
	if err := capturedJudged(input); err != nil {
		return nil, err
	}
	if err := returnedJudged(input); err != nil {
		return nil, err
	}
	if err := ifInitJudged(input); err != nil {
		return nil, err
	}
	if err := nextStatementJudged(input); err != nil {
		return nil, err
	}
	if err := orCondJudged(input); err != nil {
		return nil, err
	}
	if err := wrappedJudged(input); err != nil {
		return nil, err
	}
	if err := sharedMapperJudged(input); err != nil {
		return nil, err
	}
	if err := laterJudged(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// errMoveBad is a bad move's refusal before the shared mapping gives it its code.
var errMoveBad = errors.New("the move is bad")

// errMoveContended is a contended move's refusal before the shared mapping gives it its code.
var errMoveContended = errors.New("the move is contended")

// mapSharedMove maps a move's refusal to its code, for every caller, as refuseBoardRank does.
// corpus: judgecarry/shared-mapper-dropped
func mapSharedMove(err error) error {
	switch {
	case errors.Is(err, errMoveBad):
		return errorf(apicode.IssueClaimed, "the move is bad")
	case errors.Is(err, errMoveContended):
		return errorf(apicode.IssueClosed, "the move is contended")
	}
	return err
}

// probeSharedMove hands the shared mapping only a contended move, on a closing move alone, as
// probeEqualMove hands refuseBoardRank only ProbeOlderRelease's answer.
func probeSharedMove(state string) error {
	if state == "closing" {
		return mapSharedMove(errMoveContended)
	}
	return nil
}

// planSharedMove refuses a bad move through the shared mapping, as planBoardMove does; the
// handler answers its refusal.
// corpus+: judgecarry/shared-mapper-dropped
func planSharedMove(state string) (string, error) {
	if state == "bad" {
		return "", mapSharedMove(errMoveBad)
	}
	return state, nil
}

// sharedMapperJudged carries the probe and drops the plan, so a bad move is allowed while the call
// refuses it: the probe reaches the mapping, but never with the bad move's error.
// corpus+: judgecarry/shared-mapper-dropped
func sharedMapperJudged(state string) error {
	if err := probeSharedMove(state); err != nil {
		return err
	}
	_, _ = planSharedMove(state)
	return nil
}

// errLaterBad and errLaterContended are a later move's refusals before laterMapper gives them
// their codes.
var (
	errLaterBad       = errors.New("the later move is bad")
	errLaterContended = errors.New("the later move is contended")
)

// laterMapper maps a later move's refusal to its code, as refuseBoardRank does.
func laterMapper(err error) error {
	switch {
	case errors.Is(err, errLaterBad):
		return errorf(apicode.IssueClaimed, "the later move is bad")
	case errors.Is(err, errLaterContended):
		return errorf(apicode.IssueClosed, "the later move is contended")
	}
	return err
}

// laterPlan reads a later move's plan, as boardrank.PlanMove does: a bad move is its error.
func laterPlan(state string) (bool, error) {
	if state == "bad" {
		return false, errLaterBad
	}
	return state == "equal", nil
}

// laterProbe drops the plan's error, which the tree's census table leaves to laterPlanMove, the
// call the judge runs next (Census.Later), as probeEqualMove leaves its plan's error to
// planBoardMove.
// corpus: judgecarry/later-call-missing
func laterProbe(state string) error {
	equal, err := laterPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterPlanMove refuses a bad later move through laterMapper, as planBoardMove does; the handler
// answers its refusal.
func laterPlanMove(state string) error {
	if _, err := laterPlan(state); err != nil {
		return laterMapper(err)
	}
	return nil
}

// laterJudged carries the probe and never calls laterPlanMove, the call the probe's dropped error
// is left to: the probe reaches the plan and the mapping, so only that call is missing.
// corpus+: judgecarry/later-call-missing
func laterJudged(state string) error {
	return laterProbe(state)
}

// blankJudged binds both of the rule's results to _.
// corpus+: judgecarry/nc9-blank
func blankJudged(state string) error {
	_, _ = blankRefusal(state)
	return nil
}

// corpus: judgecarry/nc9-blank
func blankRefusal(state string) (string, error) {
	if state == "moved" {
		return "", errorf(apicode.IssueClaimed, "another session claimed the board move")
	}
	return state, nil
}

// unboundJudged calls the rule and binds nothing it answers.
// corpus+: judgecarry/unbound
func unboundJudged(state string) error {
	unboundRefusal(state)
	return nil
}

// corpus: judgecarry/unbound
func unboundRefusal(state string) error {
	if state == "closed" {
		return errorf(apicode.IssueClosed, "the issue is closed")
	}
	return nil
}

// unnamedJudged hands the rule's error to explain, which no census table names a carry helper.
// corpus+: judgecarry/unnamed-helper
func unnamedJudged(state string) error {
	return explain(unnamedRefusal(state))
}

// explain answers the error it is given.
func explain(err error) error {
	return err
}

// corpus: judgecarry/unnamed-helper
func unnamedRefusal(state string) error {
	if state == "foreign" {
		return errorf(apicode.ProjectScope, "the write names another project")
	}
	return nil
}

// unwrappedJudged wraps the rule's error with fmt.Errorf's %v.
// corpus+: judgecarry/errorf-no-w
func unwrappedJudged(state string) error {
	if err := unwrappedRefusal(state); err != nil {
		return fmt.Errorf("judge the issue: %v", err)
	}
	return nil
}

// corpus: judgecarry/errorf-no-w
func unwrappedRefusal(state string) error {
	if state == "unschematic" {
		return errorf(apicode.DocSchema, "the document's schema refuses the write")
	}
	return nil
}

// oneDownJudged carries oneDownDropped, which drops the rule's error one call down.
// corpus+: judgecarry/helper-one-down-drops
func oneDownJudged(state string) error {
	return oneDownDropped(state)
}

// corpus+: judgecarry/helper-one-down-drops
func oneDownDropped(state string) error {
	_ = oneDownRefusal(state)
	return nil
}

// corpus: judgecarry/helper-one-down-drops
func oneDownRefusal(state string) error {
	if state == "stale" {
		return errorf(apicode.PreconditionFailed, "the precondition no longer holds")
	}
	return nil
}

// goneJudged answers nil where errors.Is matches the rule's error.
// corpus+: judgecarry/errors-is-return-nil
func goneJudged(state string) error {
	err := goneRefusal(state)
	if errors.Is(err, errRowGone) {
		return nil
	}
	if err != nil {
		return err
	}
	return nil
}

// corpus: judgecarry/errors-is-return-nil
func goneRefusal(state string) error {
	switch state {
	case "gone":
		return errRowGone
	case "retired":
		return errorf(apicode.DocumentRetired, "the document is retired")
	}
	return nil
}

// draftJudged returns the rule's error only where err != nil && the state is no draft.
// corpus+: judgecarry/and-cond
func draftJudged(state string) error {
	if err := draftRefusal(state); err != nil && state != "draft" {
		return err
	}
	return nil
}

// corpus: judgecarry/and-cond
func draftRefusal(state string) error {
	if state == "contended" || state == "draft" {
		return errorf(apicode.ParentContended, "the parent's status changes under this write")
	}
	return nil
}

// capturedJudged answers the rule's error through a function literal that captures it.
// corpus+: judgecarry/closure-capture
func capturedJudged(state string) error {
	err := capturedRefusal(state)
	return func() error { return err }()
}

// corpus: judgecarry/closure-capture
func capturedRefusal(state string) error {
	if state == "unanchored" {
		return errorf(apicode.AnchorMissing, "the anchor's mark is gone")
	}
	return nil
}

// returnedJudged returns the rule's call.
func returnedJudged(state string) error {
	return returnedRefusal(state)
}

// corpus: judgecarry/admitted-return
func returnedRefusal(state string) error {
	if state == "impersonated" {
		return errorf(apicode.ActorSessionMismatch, "the step names another session")
	}
	return nil
}

// ifInitJudged carries the rule's error in an if statement's init.
func ifInitJudged(state string) error {
	if err := ifInitRefusal(state); err != nil {
		return err
	}
	return nil
}

// corpus: judgecarry/admitted-if-init
func ifInitRefusal(state string) error {
	if state == "existing" {
		return errorf(apicode.ProjectExists, "the project exists")
	}
	return nil
}

// nextStatementJudged carries the rule's error in the statement after its call.
func nextStatementJudged(state string) error {
	count, err := nextStatementRefusal(state)
	if err != nil {
		return err
	}
	if count == 0 {
		return errStepUnplanned
	}
	return nil
}

// corpus: judgecarry/admitted-next-statement
func nextStatementRefusal(state string) (int, error) {
	if state == "claimed" {
		return 0, errorf(apicode.IssueClaimed, "another session claimed the issue")
	}
	return len(state), nil
}

// orCondJudged returns the rule's error where err != nil || the state is empty.
func orCondJudged(state string) error {
	if err := orCondRefusal(state); err != nil || state == "" {
		return err
	}
	return nil
}

// corpus: judgecarry/admitted-or-cond
func orCondRefusal(state string) error {
	if state == "closed" {
		return errorf(apicode.IssueClosed, "the issue is closed")
	}
	return nil
}

// wrappedJudged wraps the rule's error with fmt.Errorf's %w.
func wrappedJudged(state string) error {
	if err := wrappedRefusal(state); err != nil {
		return fmt.Errorf("judge the issue: %w", err)
	}
	return nil
}

// corpus: judgecarry/admitted-wrap-w
func wrappedRefusal(state string) error {
	if state == "foreign" {
		return errorf(apicode.ProjectScope, "the write names another project")
	}
	return nil
}
