package api

import (
	"context"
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
		laterDroppedPlanMove(r.Method),
		labelsMergeRefused(r.Method),
		heldWrite(r.Method),
		heldFailureWrite(r.Method),
		heldPinWrite(&pinnedMove{state: r.Method}),
		heldDeeperWrite(&pinnedMove{state: r.Method}),
		reachWrite(&pinnedMove{state: r.Method}),
		tablesWrite(r.Context(), nil, &tablesMove{key: r.Method}),
		tablesSettleWrite(r.Context(), nil, &tablesMove{key: r.Method}),
		tablesUnreadWrite(r.Context(), nil, &tablesMove{key: r.Method}),
		tablesTwoWrite(r.Context(), nil, &tablesMove{key: r.Method}),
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
	if err := laterConditionJudged(input); err != nil {
		return nil, err
	}
	if err := laterArgumentJudged(input, input); err != nil {
		return nil, err
	}
	if err := laterAssignedJudged(input); err != nil {
		return nil, err
	}
	if err := laterReturnJudged(input); err != nil {
		return nil, err
	}
	if err := laterLoopJudged([]string{input}); err != nil {
		return nil, err
	}
	if err := laterDroppedJudged(input); err != nil {
		return nil, err
	}
	if err := labelsJudged(input); err != nil {
		return nil, err
	}
	if err := laterHeldJudged(input); err != nil {
		return nil, err
	}
	if err := heldBetweenJudged(input); err != nil {
		return nil, err
	}
	if err := heldAddressedJudged(input); err != nil {
		return nil, err
	}
	if err := heldFieldJudged(input); err != nil {
		return nil, err
	}
	if err := heldJudged(input); err != nil {
		return nil, err
	}
	if err := heldFailureJudged(input); err != nil {
		return nil, err
	}
	if err := heldPinJudged(input); err != nil {
		return nil, err
	}
	if err := heldDeeperJudged(input); err != nil {
		return nil, err
	}
	if err := reachJudged(input); err != nil {
		return nil, err
	}
	if err := tablesJudged(context.Background(), nil, input); err != nil {
		return nil, err
	}
	if err := tablesUnreadJudged(context.Background(), nil, input); err != nil {
		return nil, err
	}
	if err := tablesTwoJudged(context.Background(), nil, input); err != nil {
		return nil, err
	}
	if atCall, err := tablesAtCallJudged(context.Background(), nil, input); err != nil || atCall != nil {
		return atCall, err
	}
	if err := heldEarlyJudged(input); err != nil {
		return nil, err
	}
	if err := heldReassignedJudged(input); err != nil {
		return nil, err
	}
	if err := heldUnreturnedJudged(input); err != nil {
		return nil, err
	}
	if err := heldBranchJudged(input); err != nil {
		return nil, err
	}
	if err := heldAllowedJudged(input); err != nil {
		return nil, err
	}
	if err := pinnedProbe(input); err != nil {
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
// call the judge runs next (Translation.Later), as probeEqualMove leaves its plan's error to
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

// laterConditionProbe drops the plan's error, which the tree's census table leaves to
// laterPlanMove (Translation.Later).
// corpus: judgecarry/later-call-under-other-condition
func laterConditionProbe(state string) error {
	equal, err := laterPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterConditionJudged carries the probe and calls laterPlanMove only on a branch of its own, so
// a bad closing move is allowed while the call refuses it.
// corpus+: judgecarry/later-call-under-other-condition
func laterConditionJudged(state string) error {
	if err := laterConditionProbe(state); err != nil {
		return err
	}
	if state != "closing" {
		return laterPlanMove(state)
	}
	return nil
}

// laterArgumentProbe drops the plan's error, which the tree's census table leaves to
// laterPlanMove (Translation.Later).
// corpus: judgecarry/later-call-other-argument
func laterArgumentProbe(state string) error {
	equal, err := laterPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterArgumentJudged carries the probe of state and calls laterPlanMove on other, so the plan the
// probe drops is never refused.
// corpus+: judgecarry/later-call-other-argument
func laterArgumentJudged(state, other string) error {
	if err := laterArgumentProbe(state); err != nil {
		return err
	}
	return laterPlanMove(other)
}

// laterAssignedProbe drops the plan's error, which the tree's census table leaves to
// laterPlanMove (Translation.Later).
// corpus: judgecarry/later-call-argument-assigned
func laterAssignedProbe(state string) error {
	equal, err := laterPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterAssignedJudged carries the probe and calls laterPlanMove with the same expression, which it
// assigns another value first.
// corpus+: judgecarry/later-call-argument-assigned
func laterAssignedJudged(state string) error {
	if err := laterAssignedProbe(state); err != nil {
		return err
	}
	state = "even"
	return laterPlanMove(state)
}

// laterReturnProbe drops the plan's error, which the tree's census table leaves to laterPlanMove
// (Translation.Later).
// corpus: judgecarry/later-call-after-allowed-return
func laterReturnProbe(state string) error {
	equal, err := laterPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterReturnJudged carries the probe and answers allowed for a closing move before it calls
// laterPlanMove.
// corpus+: judgecarry/later-call-after-allowed-return
func laterReturnJudged(state string) error {
	if err := laterReturnProbe(state); err != nil {
		return err
	}
	if state == "closing" {
		return nil
	}
	return laterPlanMove(state)
}

// laterLoopProbe drops the plan's error, which the tree's census table leaves to laterPlanMove
// (Translation.Later).
// corpus: judgecarry/later-call-after-continue
func laterLoopProbe(state string) error {
	equal, err := laterPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterLoopJudged carries the probe of each state and goes on to the next one past laterPlanMove
// for a closing move.
// corpus+: judgecarry/later-call-after-continue
func laterLoopJudged(states []string) error {
	for _, state := range states {
		if err := laterLoopProbe(state); err != nil {
			return err
		}
		if state == "closing" {
			continue
		}
		if err := laterPlanMove(state); err != nil {
			return err
		}
	}
	return nil
}

// errDroppedBad and errDroppedContended are a dropped move's refusals before laterDroppedMapper
// gives them their codes.
var (
	errDroppedBad       = errors.New("the dropped move is bad")
	errDroppedContended = errors.New("the dropped move is contended")
)

// laterDroppedMapper maps a dropped move's refusal to its code.
// corpus+: judgecarry/later-call-result-dropped
func laterDroppedMapper(err error) error {
	switch {
	case errors.Is(err, errDroppedBad):
		return errorf(apicode.IssueClaimed, "the dropped move is bad")
	case errors.Is(err, errDroppedContended):
		return errorf(apicode.IssueClosed, "the dropped move is contended")
	}
	return err
}

// laterDroppedPlan reads a dropped move's plan: a bad move is its error.
func laterDroppedPlan(state string) (bool, error) {
	if state == "bad" {
		return false, errDroppedBad
	}
	return state == "equal", nil
}

// laterDroppedProbe drops the plan's error, which the tree's census table leaves to
// laterDroppedPlanMove (Translation.Later).
// corpus: judgecarry/later-call-result-dropped
func laterDroppedProbe(state string) error {
	equal, err := laterDroppedPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterDroppedMapper(errDroppedContended)
}

// laterDroppedPlanMove refuses a bad dropped move through laterDroppedMapper; the handler answers
// its refusal.
func laterDroppedPlanMove(state string) error {
	if _, err := laterDroppedPlan(state); err != nil {
		return laterDroppedMapper(err)
	}
	return nil
}

// laterDroppedJudged carries the probe and calls laterDroppedPlanMove after it, and drops what
// that call answers.
// corpus+: judgecarry/later-call-result-dropped
func laterDroppedJudged(state string) error {
	if err := laterDroppedProbe(state); err != nil {
		return err
	}
	_ = laterDroppedPlanMove(state)
	return nil
}

// labelsCapRefusal refuses labels past the cap, as labelsMergeRefusal does.
func labelsCapRefusal(state string) error {
	if state == "crowded" {
		return errorf(apicode.InvalidBody, "the labels pass the cap")
	}
	return nil
}

// labelsOfMerge is the labels a merge leaves, none past the cap; the tree's census table leaves the
// cap's refusal to labelsMergeRefused (Translation.Later), as patchLabelsOf leaves it to
// patchLabelsMergeRefusal.
// corpus: judgecarry/later-call-missing-labels
func labelsOfMerge(state string) []string {
	if labelsCapRefusal(state) == nil {
		return []string{state}
	}
	return nil
}

// labelsMergeRefused refuses a merge past the cap, as patchLabelsMergeRefusal does; the handler
// answers its refusal.
func labelsMergeRefused(state string) error {
	return labelsCapRefusal(state)
}

// labelsJudged reads the labels of the merge and never refuses a merge past the cap, which
// labelsOfMerge reaches, so such a merge is allowed while the call refuses it.
// corpus+: judgecarry/later-call-missing-labels
func labelsJudged(state string) error {
	if len(labelsOfMerge(state)) > 1 {
		return errStepUnplanned
	}
	return nil
}

// laterHeldProbe drops the plan's error, which the tree's census table leaves to laterPlanMove
// (Translation.Later).
// corpus: judgecarry/admitted-later-call
func laterHeldProbe(state string) error {
	equal, err := laterPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterHeldJudged carries the probe of a closing move, then laterPlanMove of every move with the
// same argument, as judgeIssueWrite carries probeEqualMove and then planBoardMove.
// corpus+: judgecarry/admitted-later-call
func laterHeldJudged(state string) error {
	if state == "closing" {
		if err := laterHeldProbe(state); err != nil {
			return err
		}
	}
	if err := laterPlanMove(state); err != nil {
		return err
	}
	return nil
}

// pinnedProbe drops the plan's error where the tree's census table names its clause
// (Census.Translations), with a pin of its code from before an edit that moved it.
// corpus: judgecarry/translation-code-moved
func pinnedProbe(state string) error {
	equal, err := laterPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterBad)
}

// heldNote counts a move's state; it answers no refusal.
func heldNote(state string) int {
	return len(state)
}

// heldBetweenProbe drops the plan's error, which the tree's census table leaves to laterPlanMove
// (Translation.Later).
// corpus: judgecarry/later-call-one-call-between
func heldBetweenProbe(state string) error {
	equal, err := laterPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// heldBetweenJudged carries the probe and calls laterPlanMove with the same argument, with another
// call between the two.
// corpus+: judgecarry/later-call-one-call-between
func heldBetweenJudged(state string) error {
	if err := heldBetweenProbe(state); err != nil {
		return err
	}
	_ = heldNote(state)
	if err := laterPlanMove(state); err != nil {
		return err
	}
	return nil
}

// heldAddressedProbe drops the plan's error, which the tree's census table leaves to laterPlanMove
// (Translation.Later).
// corpus: judgecarry/later-call-argument-addressed
func heldAddressedProbe(state string) error {
	equal, err := laterPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// heldAddressedJudged carries the probe and calls laterPlanMove next with the same argument, whose
// address it takes between the two.
// corpus+: judgecarry/later-call-argument-addressed
func heldAddressedJudged(state string) error {
	if err := heldAddressedProbe(state); err != nil {
		return err
	}
	kept := &state
	_ = kept
	if err := laterPlanMove(state); err != nil {
		return err
	}
	return nil
}

// heldMove is a move a probe and its plan read.
type heldMove struct {
	state string
}

// heldMovePlan refuses a bad move through laterMapper, as planBoardMove does.
func heldMovePlan(move heldMove) error {
	if _, err := laterPlan(move.state); err != nil {
		return laterMapper(err)
	}
	return nil
}

// heldFieldProbe drops the plan's error, which the tree's census table leaves to heldMovePlan
// (Translation.Later).
// corpus: judgecarry/later-call-operand-field-written
func heldFieldProbe(move heldMove) error {
	equal, err := laterPlan(move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// heldFieldJudged carries the probe of a move and calls heldMovePlan next with the same move, a
// field of which it writes between the two.
// corpus+: judgecarry/later-call-operand-field-written
func heldFieldJudged(state string) error {
	move := heldMove{state: state}
	if err := heldFieldProbe(move); err != nil {
		return err
	}
	move.state += "/moved"
	if err := heldMovePlan(move); err != nil {
		return err
	}
	return nil
}

// heldEarlierRefusal refuses a move the write refuses before it plans it, as
// refuseP0BeforeSettlement does.
func heldEarlierRefusal(state string) error {
	if state == "earlier" {
		return errorf(apicode.IssueClosed, "the issue is refused before its move is planned")
	}
	return heldDeeperRefusal(state)
}

// heldDeeperRefusal is a refusal heldEarlierRefusal makes through a call of its own.
func heldDeeperRefusal(state string) error {
	if state == "deeper" {
		return errorf(apicode.PreconditionFailed, "the issue is refused one call deeper")
	}
	return nil
}

// heldSplit splits an error into the refusal its caller holds and the failure it answers at once,
// as deferredRefusal does.
func heldSplit(err error) (refusal, failure error) {
	var refused *apiError
	if errors.As(err, &refused) {
		return err, nil
	}
	return nil, err
}

// heldProbe drops the plan's error, which the tree's census table leaves to laterPlanMove
// (Translation.Later), with the code of the judge and the write that make both calls, and of what
// the write runs between them, pinned (Translation.Holds).
// corpus: judgecarry/admitted-later-call-held
func heldProbe(state string) error {
	equal, err := laterPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// heldWrite runs the probe and the earlier refusal of a closing move, then plans every move, as
// writeIssueAttempt runs probeEqualMove, refuseP0BeforeSettlement and planBoardMove.
// corpus+: judgecarry/admitted-later-call-held
func heldWrite(state string) error {
	if state == "closing" {
		if err := heldProbe(state); err != nil {
			return err
		}
		if err := heldEarlierRefusal(state); err != nil {
			return err
		}
	}
	return laterPlanMove(state)
}

// heldJudged carries the probe of a closing move, makes laterPlanMove next and holds its answer past
// the earlier refusal, to return it where the write answers it, as judgeIssueWrite holds
// planBoardMove's.
// corpus+: judgecarry/admitted-later-call-held
func heldJudged(state string) error {
	if state == "closing" {
		if err := heldProbe(state); err != nil {
			return err
		}
	}
	held := laterPlanMove(state)
	if state == "closing" {
		if err := heldEarlierRefusal(state); err != nil {
			return err
		}
	}
	if held != nil {
		return held
	}
	return nil
}

// heldFailureProbe drops the plan's error, which the tree's census table leaves to laterPlanMove
// (Translation.Later), with the code of the functions that make both calls, and of what the write
// runs between them, pinned (Translation.Holds).
// corpus: judgecarry/admitted-later-call-held-failure-at-once
func heldFailureProbe(state string) error {
	equal, err := laterPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// heldFailureWrite runs the probe and the earlier refusal of a closing move, then plans every move.
// corpus+: judgecarry/admitted-later-call-held-failure-at-once
func heldFailureWrite(state string) error {
	if state == "closing" {
		if err := heldFailureProbe(state); err != nil {
			return err
		}
		if err := heldEarlierRefusal(state); err != nil {
			return err
		}
	}
	return laterPlanMove(state)
}

// heldFailureJudged holds the plan's refusal past the earlier refusal, as heldJudged does, and
// answers at once a failure of the plan that is no refusal (heldSplit).
// corpus+: judgecarry/admitted-later-call-held-failure-at-once
func heldFailureJudged(state string) error {
	if state == "closing" {
		if err := heldFailureProbe(state); err != nil {
			return err
		}
	}
	held := laterPlanMove(state)
	if _, failure := heldSplit(held); failure != nil {
		return failure
	}
	if state == "closing" {
		if err := heldEarlierRefusal(state); err != nil {
			return err
		}
	}
	if held != nil {
		return held
	}
	return nil
}

// pinnedMove is a move a write hands its predicates through a pointer, with the labels it carries,
// as writeIssueAttempt hands call.
type pinnedMove struct {
	state  string
	labels []string
}

// pinnedPlan refuses a bad move through laterMapper, as planBoardMove does.
func pinnedPlan(move *pinnedMove) error {
	if _, err := laterPlan(move.state); err != nil {
		return laterMapper(err)
	}
	return nil
}

// pinnedRefusal refuses a move the write refuses before it plans it, handed the move, as
// refuseUnauthorizedCloseBeforeSettlement is handed call.
func pinnedRefusal(move *pinnedMove) error {
	if move.state == "earlier" {
		return errorf(apicode.IssueClosed, "the issue is refused before its move is planned")
	}
	return pinnedDeeper(move)
}

// pinnedDeeper is a refusal pinnedRefusal makes through a call of its own, handed the move.
func pinnedDeeper(move *pinnedMove) error {
	if move.state == "deeper" {
		return errorf(apicode.PreconditionFailed, "the issue is refused one call deeper")
	}
	return nil
}

// pinnedLabelled counts labels a write copied from a move, which share the move's memory.
func pinnedLabelled(labels []string) int {
	return len(labels)
}

// pinnedNoted measures a move's state, a string, through which no callee can write.
func pinnedNoted(state string) int {
	return len(state)
}

// pinnedCount is a value no reference of a pinnedMove's types can reach.
type pinnedCount struct {
	n *int
}

// pinnedCounted reads a count, which shares no memory with a move.
func pinnedCounted(count *pinnedCount) int {
	if count.n == nil {
		return 0
	}
	return *count.n
}

// reachProbe drops the plan's error, which the tree's census table leaves to pinnedPlan
// (Translation.Later), with the code of each function the write hands a value that can share
// memory with the move pinned (Translation.Holds): the earlier refusal, its call one deeper, and
// the count of the labels the write copied from the move, but neither the state's measure nor the
// count's read.
// corpus: judgecarry/admitted-later-call-held-pins
func reachProbe(move *pinnedMove) error {
	equal, err := laterPlan(move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// reachWrite runs the probe and the earlier refusal of a closing move, hands the move's labels,
// its state and a count of its own to calls of their own, then plans every move.
// corpus+: judgecarry/admitted-later-call-held-pins
func reachWrite(move *pinnedMove) error {
	if move.state == "closing" {
		if err := reachProbe(move); err != nil {
			return err
		}
		if err := pinnedRefusal(move); err != nil {
			return err
		}
		labels := move.labels
		pinnedLabelled(labels)
		pinnedNoted(move.state)
		pinnedCounted(&pinnedCount{})
	}
	return pinnedPlan(move)
}

// reachJudged holds the plan's answer past the earlier refusal, as heldJudged does.
// corpus+: judgecarry/admitted-later-call-held-pins
func reachJudged(state string) error {
	move := &pinnedMove{state: state}
	if state == "closing" {
		if err := reachProbe(move); err != nil {
			return err
		}
	}
	held := pinnedPlan(move)
	if state == "closing" {
		if err := pinnedRefusal(move); err != nil {
			return err
		}
	}
	if held != nil {
		return held
	}
	return nil
}

// heldPinProbe drops the plan's error, which the tree's census table leaves to pinnedPlan
// (Translation.Later), with a pin in its Holds of the code of the earlier refusal from before an
// edit that moved it.
// corpus: judgecarry/later-held-write-pin-moved
func heldPinProbe(move *pinnedMove) error {
	equal, err := laterPlan(move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// heldPinWrite runs the probe and the earlier refusal of a closing move, then plans every move.
// corpus+: judgecarry/later-held-write-pin-moved
func heldPinWrite(move *pinnedMove) error {
	if move.state == "closing" {
		if err := heldPinProbe(move); err != nil {
			return err
		}
		if err := pinnedRefusal(move); err != nil {
			return err
		}
	}
	return pinnedPlan(move)
}

// heldPinJudged holds the plan's answer past the earlier refusal, as heldJudged does.
// corpus+: judgecarry/later-held-write-pin-moved
func heldPinJudged(state string) error {
	move := &pinnedMove{state: state}
	if state == "closing" {
		if err := heldPinProbe(move); err != nil {
			return err
		}
	}
	held := pinnedPlan(move)
	if state == "closing" {
		if err := pinnedRefusal(move); err != nil {
			return err
		}
	}
	if held != nil {
		return held
	}
	return nil
}

// heldDeeperProbe drops the plan's error, which the tree's census table leaves to pinnedPlan
// (Translation.Later), with a pin in its Holds of the code of the refusal the earlier refusal
// makes one call deeper from before an edit that moved it.
// corpus: judgecarry/later-held-write-deeper-pin-moved
func heldDeeperProbe(move *pinnedMove) error {
	equal, err := laterPlan(move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// heldDeeperWrite runs the probe and the earlier refusal of a closing move, then plans every move.
// corpus+: judgecarry/later-held-write-deeper-pin-moved
func heldDeeperWrite(move *pinnedMove) error {
	if move.state == "closing" {
		if err := heldDeeperProbe(move); err != nil {
			return err
		}
		if err := pinnedRefusal(move); err != nil {
			return err
		}
	}
	return pinnedPlan(move)
}

// heldDeeperJudged holds the plan's answer past the earlier refusal, as heldJudged does.
// corpus+: judgecarry/later-held-write-deeper-pin-moved
func heldDeeperJudged(state string) error {
	move := &pinnedMove{state: state}
	if state == "closing" {
		if err := heldDeeperProbe(move); err != nil {
			return err
		}
	}
	held := pinnedPlan(move)
	if state == "closing" {
		if err := pinnedRefusal(move); err != nil {
			return err
		}
	}
	if held != nil {
		return held
	}
	return nil
}

// heldEarlyProbe drops the plan's error, which the tree's census table leaves to laterPlanMove
// (Translation.Later), with a pin in its Holds of the code of heldEarlyJudged from before its
// check moved.
// corpus: judgecarry/later-held-check-earlier
func heldEarlyProbe(state string) error {
	equal, err := laterPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// heldEarlyJudged holds the plan's answer as heldJudged does, but returns it one refusal earlier
// than the write answers it: before the earlier refusal.
// corpus+: judgecarry/later-held-check-earlier
func heldEarlyJudged(state string) error {
	if state == "closing" {
		if err := heldEarlyProbe(state); err != nil {
			return err
		}
	}
	held := laterPlanMove(state)
	if held != nil {
		return held
	}
	if state == "closing" {
		if err := heldEarlierRefusal(state); err != nil {
			return err
		}
	}
	return nil
}

// heldReassignedProbe drops the plan's error, which the tree's census table leaves to
// laterDroppedPlanMove (Translation.Later).
// corpus: judgecarry/later-held-reassigned
func heldReassignedProbe(state string) error {
	equal, err := laterDroppedPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterDroppedMapper(errDroppedContended)
}

// heldReassignedJudged makes laterDroppedPlanMove next after the probe and holds its answer, which
// it assigns again before its check.
// corpus+: judgecarry/later-held-reassigned
func heldReassignedJudged(state string) error {
	if err := heldReassignedProbe(state); err != nil {
		return err
	}
	held := laterDroppedPlanMove(state)
	if state == "again" {
		held = nil
	}
	if held != nil {
		return held
	}
	return nil
}

// heldUnreturnedProbe drops the plan's error, which the tree's census table leaves to
// laterDroppedPlanMove (Translation.Later).
// corpus: judgecarry/later-held-unreturned
func heldUnreturnedProbe(state string) error {
	equal, err := laterDroppedPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterDroppedMapper(errDroppedContended)
}

// heldUnreturnedJudged makes laterDroppedPlanMove next after the probe and answers a failure of it
// at once, but no check further on returns its refusal: it ends on the earlier refusal's answer.
// corpus+: judgecarry/later-held-unreturned
func heldUnreturnedJudged(state string) error {
	if err := heldUnreturnedProbe(state); err != nil {
		return err
	}
	held := laterDroppedPlanMove(state)
	if _, failure := heldSplit(held); failure != nil {
		return failure
	}
	return heldEarlierRefusal(state)
}

// heldBranchProbe drops the plan's error, which the tree's census table leaves to
// laterDroppedPlanMove (Translation.Later).
// corpus: judgecarry/later-held-check-in-branch
func heldBranchProbe(state string) error {
	equal, err := laterDroppedPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterDroppedMapper(errDroppedContended)
}

// heldBranchJudged makes laterDroppedPlanMove next after the probe and holds its answer, which only
// a branch checks.
// corpus+: judgecarry/later-held-check-in-branch
func heldBranchJudged(state string) error {
	if err := heldBranchProbe(state); err != nil {
		return err
	}
	held := laterDroppedPlanMove(state)
	if state == "branch" {
		if held != nil {
			return held
		}
	}
	return nil
}

// heldAllowedProbe drops the plan's error, which the tree's census table leaves to
// laterDroppedPlanMove (Translation.Later).
// corpus: judgecarry/later-held-allowed-return
func heldAllowedProbe(state string) error {
	equal, err := laterDroppedPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterDroppedMapper(errDroppedContended)
}

// heldAllowedJudged makes laterDroppedPlanMove next after the probe and holds its answer, past a
// return of no error before its check.
// corpus+: judgecarry/later-held-allowed-return
func heldAllowedJudged(state string) error {
	if err := heldAllowedProbe(state); err != nil {
		return err
	}
	held := laterDroppedPlanMove(state)
	if state == "allowed" {
		return nil
	}
	if held != nil {
		return held
	}
	return nil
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
