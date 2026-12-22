package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func (s *server) handleResults(w http.ResponseWriter, r *http.Request) {
	dropped, droppedErr := droppedConflictOf(r.Method)
	conflict, conflictErr := parentConflictOf(r.Method)
	for _, err := range []error{droppedErr, conflictErr} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	for _, refusal := range []*apiError{dropped, conflict} {
		if refusal != nil {
			s.writeHandlerError(w, r, refusal)
			return
		}
	}
}

func (s *server) judgeResults(input string) (*ruleAtCall, error) {
	if err := conflictIgnored(input); err != nil {
		return nil, err
	}
	if err := conflictChecked(input); err != nil {
		return nil, err
	}
	if err := moveChecked(input); err != nil {
		return nil, err
	}
	if err := pinnedMoveChecked(input); err != nil {
		return nil, err
	}
	if err := labelsChecked(input); err != nil {
		return nil, err
	}
	if err := looseChecked(input); err != nil {
		return nil, err
	}
	if err := bodyChecked(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// conflictIgnored carries the rule's error and binds its conflict to _.
// corpus+: judgecarry/conflict-result-dropped
func conflictIgnored(state string) error {
	_, err := droppedConflictOf(state)
	if err != nil {
		return err
	}
	return nil
}

// corpus: judgecarry/conflict-result-dropped
func droppedConflictOf(state string) (*apiError, error) {
	if state == "" {
		return nil, errStepUnplanned
	}
	if state == "contended" {
		return errorf(apicode.ParentContended, "the parent's status changes under this write"), nil
	}
	return nil, nil
}

// conflictChecked carries the rule's error, then its conflict.
func conflictChecked(state string) error {
	conflict, err := parentConflictOf(state)
	if err != nil {
		return err
	}
	if conflict != nil {
		return conflict
	}
	return nil
}

// corpus: judgecarry/admitted-second-result
func parentConflictOf(state string) (*apiError, error) {
	if state == "" {
		return nil, errStepUnplanned
	}
	if state == "parent-closed" {
		return errorf(apicode.IssueClosed, "the parent issue is closed"), nil
	}
	return nil, nil
}

// movePlan is a planned board move, whose conflict holds the refusal its parent's status makes.
type movePlan struct {
	target   string
	conflict error
}

// planMove plans the move; only the judge's walk runs it.
func planMove(state string) (*movePlan, error) {
	if state == "" {
		return nil, errStepUnplanned
	}
	plan := &movePlan{target: state}
	if state == "contended" {
		plan.conflict = errorf(apicode.ParentContended, "the parent's status changes under this move")
	}
	return plan, nil
}

// A planned move's conflict is never read.
// corpus: judgecarry/struct-field-refusal-dropped
func moveChecked(state string) error {
	plan, err := planMove(state)
	if err != nil {
		return err
	}
	if plan.target != state {
		return errStepUnplanned
	}
	return nil
}

// pinnedMoveChecked returns a planned move's conflict after its error, as the tree's census table
// says (Census.Results), with a pin of its code from before an edit that moved it.
// corpus: judgecarry/result-code-moved
func pinnedMoveChecked(state string) error {
	plan, err := planMove(state)
	if err != nil {
		return err
	}
	if plan.target != state {
		return errStepUnplanned
	}
	return plan.conflict
}

// labelFailures answers the refusal of each label the step sets; only the judge's walk runs it.
func labelFailures(state string) ([]error, error) {
	if state == "" {
		return nil, errStepUnplanned
	}
	var failures []error
	if state == "unschematic" {
		failures = append(failures, errorf(apicode.DocSchema, "a label's schema refuses its value"))
	}
	return failures, nil
}

// The labels' refusals are only counted.
// corpus: judgecarry/slice-result-dropped
func labelsChecked(state string) error {
	failures, err := labelFailures(state)
	if err != nil {
		return err
	}
	if len(failures) > 1 {
		return errStepUnplanned
	}
	return nil
}

// decodeLoose decodes the step's body into any value; only the judge's walk runs it.
func decodeLoose(state string) (any, error) {
	if state == "" {
		return nil, errStepUnplanned
	}
	if state == "retired" {
		return errorf(apicode.DocumentRetired, "the document is retired"), nil
	}
	return state, nil
}

// The decoded any is only tested against nil.
// corpus: judgecarry/any-result-dropped
func looseChecked(state string) error {
	decoded, err := decodeLoose(state)
	if err != nil {
		return err
	}
	if decoded == nil {
		return errStepUnplanned
	}
	return nil
}

// decodedBody is a decoded step body, whose fields reach only any.
type decodedBody struct {
	fields map[string]any
}

func decodeBody(state string) (*decodedBody, error) {
	if state == "" {
		return nil, errStepUnplanned
	}
	return &decodedBody{fields: map[string]any{"state": state}}, nil
}

// corpus: judgecarry/admitted-struct-result
func bodyChecked(state string) error {
	decoded, err := decodeBody(state)
	if err != nil {
		return err
	}
	if len(decoded.fields) == 0 {
		return errStepUnplanned
	}
	return nil
}
