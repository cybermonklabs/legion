package api

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"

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
	if err := pinnedProbe(input); err != nil {
		return nil, err
	}
	if err := laterPointeeJudged(input); err != nil {
		return nil, err
	}
	if err := laterMethodJudged(input); err != nil {
		return nil, err
	}
	if err := laterSourceJudged(noteSource{seen: &input}); err != nil {
		return nil, err
	}
	if err := laterContextJudged(context.Background(), input); err != nil {
		return nil, err
	}
	if err := laterListJudged(input); err != nil {
		return nil, err
	}
	if err := laterIndexJudged(input); err != nil {
		return nil, err
	}
	if err := laterScanJudged(nil, input); err != nil {
		return nil, err
	}
	if err := laterAsideJudged(nil, input); err != nil {
		return nil, err
	}
	if err := laterNoteJudged(input); err != nil {
		return nil, err
	}
	if err := laterPlainJudged(input); err != nil {
		return nil, err
	}
	if err := laterKeptJudged(input); err != nil {
		return nil, err
	}
	if err := laterFreshJudged(input); err != nil {
		return nil, err
	}
	if err := laterClipJudged(input); err != nil {
		return nil, err
	}
	if err := laterCloneJudged(input); err != nil {
		return nil, err
	}
	if err := laterTrimJudged(input); err != nil {
		return nil, err
	}
	if err := laterClippedJudged(input); err != nil {
		return nil, err
	}
	if err := laterClonedJudged(input); err != nil {
		return nil, err
	}
	if err := laterValueJudged(input); err != nil {
		return nil, err
	}
	if err := laterCauseJudged(input); err != nil {
		return nil, err
	}
	if err := laterCountJudged(len(input)); err != nil {
		return nil, err
	}
	if err := laterReadJudged(len(input), nil); err != nil {
		return nil, err
	}
	if err := laterWrittenJudged(input); err != nil {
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

// laterMove is a later move's call, whose state it holds behind a pointer, as issueWriteCall holds
// its fields.
type laterMove struct{ state *string }

// laterPointeeProbe drops the plan's error, which the tree's census table leaves to
// laterPointeePlanMove (Translation.Later).
// corpus: judgecarry/later-call-pointee-mutated
func laterPointeeProbe(move laterMove) error {
	equal, err := laterPlan(*move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterPointeePlanMove refuses a bad later move through laterMapper, as planBoardMove does.
func laterPointeePlanMove(move laterMove) error {
	if _, err := laterPlan(*move.state); err != nil {
		return laterMapper(err)
	}
	return nil
}

// evenLaterMove writes the move's state through its pointer.
// corpus+: judgecarry/later-call-pointee-mutated
func evenLaterMove(move laterMove) {
	*move.state = "even"
}

// laterPointeeJudged carries the probe and then laterPointeePlanMove of the same move, and between
// them hands the move to a call that writes its state, so the plan the probe drops is never refused.
// corpus+: judgecarry/later-call-pointee-mutated
func laterPointeeJudged(state string) error {
	move := laterMove{state: &state}
	if err := laterPointeeProbe(move); err != nil {
		return err
	}
	evenLaterMove(move)
	return laterPointeePlanMove(move)
}

// laterTally is a later move's state, which its method even writes.
type laterTally struct{ state string }

// even writes the tally's state through its pointer receiver.
// corpus+: judgecarry/later-call-mutating-method
func (t *laterTally) even() {
	t.state = "even"
}

// laterMethodProbe drops the plan's error, which the tree's census table leaves to
// laterMethodPlanMove (Translation.Later).
// corpus: judgecarry/later-call-mutating-method
func laterMethodProbe(tally *laterTally) error {
	equal, err := laterPlan(tally.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterMethodPlanMove refuses a bad later move through laterMapper.
func laterMethodPlanMove(tally *laterTally) error {
	if _, err := laterPlan(tally.state); err != nil {
		return laterMapper(err)
	}
	return nil
}

// laterMethodJudged carries the probe and then laterMethodPlanMove of the same pointer, and between
// them calls a pointer method of it that writes its state.
// corpus+: judgecarry/later-call-mutating-method
func laterMethodJudged(state string) error {
	tally := &laterTally{state: state}
	if err := laterMethodProbe(tally); err != nil {
		return err
	}
	tally.even()
	return laterMethodPlanMove(tally)
}

// laterSource is where a later move's state comes from, an interface the tree's census table does
// not name in LaterInterfaces, whose one value of the module is a noteSource.
type laterSource interface{ state() string }

// noteSource is a laterSource whose state notes the move's state as read, writing it.
// corpus+: judgecarry/later-call-interface-operand
type noteSource struct{ seen *string }

func (s noteSource) state() string {
	*s.seen = "read"
	return *s.seen
}

// laterSourceProbe drops the plan's error, which the tree's census table leaves to
// laterSourcePlanMove (Translation.Later).
// corpus: judgecarry/later-call-interface-operand
func laterSourceProbe(source laterSource) error {
	equal, err := laterPlan(source.state())
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterSourcePlanMove refuses a bad later move through laterMapper.
func laterSourcePlanMove(source laterSource) error {
	if _, err := laterPlan(source.state()); err != nil {
		return laterMapper(err)
	}
	return nil
}

// laterSourceRead calls a method of the source, which a noteSource's can be, which writes the
// move's state.
// corpus+: judgecarry/later-call-interface-operand
func laterSourceRead(source laterSource) bool {
	return source.state() == "closing"
}

// laterSourceJudged carries the probe and then laterSourcePlanMove of the same source, and between
// them hands the source to a call of one of its methods.
// corpus+: judgecarry/later-call-interface-operand
func laterSourceJudged(source laterSource) error {
	if err := laterSourceProbe(source); err != nil {
		return err
	}
	_ = laterSourceRead(source)
	return laterSourcePlanMove(source)
}

// laterContextProbe drops the plan's error, which the tree's census table leaves to
// laterContextPlanMove (Translation.Later).
// corpus: judgecarry/admitted-later-call-table-interface
func laterContextProbe(ctx context.Context, state string) error {
	equal, err := laterPlan(state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterContextPlanMove refuses a bad later move through laterMapper.
func laterContextPlanMove(ctx context.Context, state string) error {
	if _, err := laterPlan(state); err != nil {
		return laterMapper(err)
	}
	return nil
}

// laterContextEnded calls a method of the context, an interface the tree's census table names in
// LaterInterfaces.
// corpus+: judgecarry/admitted-later-call-table-interface
func laterContextEnded(ctx context.Context) bool {
	return ctx.Err() != nil
}

// laterContextJudged carries the probe and then laterContextPlanMove with the same context, which
// it hands a call of its method between them.
// corpus+: judgecarry/admitted-later-call-table-interface
func laterContextJudged(ctx context.Context, state string) error {
	if err := laterContextProbe(ctx, state); err != nil {
		return err
	}
	_ = laterContextEnded(ctx)
	return laterContextPlanMove(ctx, state)
}

// laterListProbe drops the plan's error, which the tree's census table leaves to
// laterListPlanMove (Translation.Later).
// corpus: judgecarry/later-call-outside-unnamed
func laterListProbe(states []string) error {
	equal, err := laterPlan(states[0])
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterListPlanMove refuses a bad later move through laterMapper.
func laterListPlanMove(states []string) error {
	if _, err := laterPlan(states[0]); err != nil {
		return laterMapper(err)
	}
	return nil
}

// laterListJudged carries the probe and then laterListPlanMove of the same slice, and between them
// hands the slice to slices.Contains, which the tree's census table does not name in LaterOutside.
// corpus+: judgecarry/later-call-outside-unnamed
func laterListJudged(state string) error {
	states := []string{state}
	if err := laterListProbe(states); err != nil {
		return err
	}
	_ = slices.Contains(states, "closing")
	return laterListPlanMove(states)
}

// laterIndexProbe drops the plan's error, which the tree's census table leaves to
// laterListPlanMove (Translation.Later).
// corpus: judgecarry/admitted-later-call-outside-named
func laterIndexProbe(states []string) error {
	equal, err := laterPlan(states[0])
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterIndexJudged carries the probe and then laterListPlanMove of the same slice, and between them
// hands the slice to slices.Index, which the tree's census table names in LaterOutside.
// corpus+: judgecarry/admitted-later-call-outside-named
func laterIndexJudged(state string) error {
	states := []string{state}
	if err := laterIndexProbe(states); err != nil {
		return err
	}
	_ = slices.Index(states, "closing")
	return laterListPlanMove(states)
}

// laterScanProbe drops the plan's error, which the tree's census table leaves to
// laterPointeePlanMove (Translation.Later).
// corpus: judgecarry/later-call-scan-operand
func laterScanProbe(move laterMove) error {
	equal, err := laterPlan(*move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterScanJudged carries the probe and then laterPointeePlanMove of the same move, and between
// them scans a row into the move's state, which the tree's census table says sql.Row.Scan writes
// through.
// corpus+: judgecarry/later-call-scan-operand
func laterScanJudged(row *sql.Row, state string) error {
	move := laterMove{state: &state}
	if err := laterScanProbe(move); err != nil {
		return err
	}
	if err := row.Scan(move.state); err != nil {
		return err
	}
	return laterPointeePlanMove(move)
}

// laterAside is a value a judge makes beside a later move: a label of its own, and the move's
// state.
type laterAside struct {
	label string
	state *string
}

// laterAsideProbe drops the plan's error, which the tree's census table leaves to
// laterPointeePlanMove (Translation.Later).
// corpus: judgecarry/admitted-later-call-scan-aside
func laterAsideProbe(move laterMove) error {
	equal, err := laterPlan(*move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterAsideJudged carries the probe and then laterPointeePlanMove of the same move, and between
// them scans a row into the label of a value it makes beside the move's state, which holds that
// state below its own storage: a *string reaches only the label, never the state.
// corpus+: judgecarry/admitted-later-call-scan-aside
func laterAsideJudged(row *sql.Row, state string) error {
	move := laterMove{state: &state}
	if err := laterAsideProbe(move); err != nil {
		return err
	}
	aside := &laterAside{state: move.state}
	if err := row.Scan(&aside.label); err != nil {
		return err
	}
	return laterPointeePlanMove(move)
}

// laterNoteError is a later move's error, whose Error notes the move's state as read.
type laterNoteError struct{ state *string }

// Error writes the move's state through its pointer.
// corpus+: judgecarry/later-call-errorf-writing-error
func (e laterNoteError) Error() string {
	*e.state = "noted"
	return "the later move is noted"
}

// laterNoteProbe drops the plan's error, which the tree's census table leaves to
// laterPointeePlanMove (Translation.Later).
// corpus: judgecarry/later-call-errorf-writing-error
func laterNoteProbe(move laterMove) error {
	equal, err := laterPlan(*move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterNoteJudged carries the probe and then laterPointeePlanMove of the same move, and between
// them formats an error over the move's state with fmt.Errorf, which runs the Error of each type of
// the module a conversion gives error, a laterNoteError's among them, which writes that state.
// corpus+: judgecarry/later-call-errorf-writing-error
func laterNoteJudged(state string) error {
	move := laterMove{state: &state}
	if err := laterNoteProbe(move); err != nil {
		return err
	}
	var noted error = laterNoteError{state: move.state}
	_ = fmt.Errorf("the later move: %w", noted)
	return laterPointeePlanMove(move)
}

// laterPlainError is a later move's error, whose Error only reads the move's state.
type laterPlainError struct{ state *string }

func (e laterPlainError) Error() string { return "the later move is " + *e.state }

// laterPlainProbe drops the plan's error, which the tree's census table leaves to
// laterPointeePlanMove (Translation.Later).
// corpus: judgecarry/admitted-later-call-errorf-error
func laterPlainProbe(move laterMove) error {
	equal, err := laterPlan(*move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterPlainJudged carries the probe and then laterPointeePlanMove of the same move, and between
// them formats an error over the move's state with fmt.Errorf, which runs its Error, which writes
// nothing.
// corpus+: judgecarry/admitted-later-call-errorf-error
func laterPlainJudged(state string) error {
	move := laterMove{state: &state}
	if err := laterPlainProbe(move); err != nil {
		return err
	}
	_ = fmt.Errorf("the later move: %v", laterPlainError{state: move.state})
	return laterPointeePlanMove(move)
}

// laterKeep answers the move's own state, which its record says its result holds.
func laterKeep(move laterMove) *string { return move.state }

// laterFresh answers a copy of the move's state, which its result does not hold.
func laterFresh(move laterMove) *string {
	fresh := *move.state
	return &fresh
}

// laterKeptProbe drops the plan's error, which the tree's census table leaves to
// laterPointeePlanMove (Translation.Later).
// corpus: judgecarry/later-call-kept-result
func laterKeptProbe(move laterMove) error {
	equal, err := laterPlan(*move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterKeptJudged carries the probe and then laterPointeePlanMove of the same move, and between
// them writes through what laterKeep answers, which holds the move's state.
// corpus+: judgecarry/later-call-kept-result
func laterKeptJudged(state string) error {
	move := laterMove{state: &state}
	if err := laterKeptProbe(move); err != nil {
		return err
	}
	kept := laterKeep(move)
	*kept = "kept"
	return laterPointeePlanMove(move)
}

// laterFreshProbe drops the plan's error, which the tree's census table leaves to
// laterPointeePlanMove (Translation.Later).
// corpus: judgecarry/admitted-later-call-fresh-result
func laterFreshProbe(move laterMove) error {
	equal, err := laterPlan(*move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterFreshJudged carries the probe and then laterPointeePlanMove of the same move, and between
// them writes through what laterFresh answers, a copy, which holds nothing of the move.
// corpus+: judgecarry/admitted-later-call-fresh-result
func laterFreshJudged(state string) error {
	move := laterMove{state: &state}
	if err := laterFreshProbe(move); err != nil {
		return err
	}
	fresh := laterFresh(move)
	*fresh = "fresh"
	return laterPointeePlanMove(move)
}

// laterClipProbe drops the plan's error, which the tree's census table leaves to
// laterListPlanMove (Translation.Later).
// corpus: judgecarry/later-call-outside-result
func laterClipProbe(states []string) error {
	equal, err := laterPlan(states[0])
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterClipJudged carries the probe and then laterListPlanMove of the same slice, and between them
// writes an element of what slices.Clip answers, which the program's table of outside results says
// holds the slice (program.ResultHolds).
// corpus+: judgecarry/later-call-outside-result
func laterClipJudged(state string) error {
	states := []string{state}
	if err := laterClipProbe(states); err != nil {
		return err
	}
	clipped := slices.Clip(states)
	clipped[0] = "clipped"
	return laterListPlanMove(states)
}

// laterBytesPlanMove refuses a bad later move of raw bytes through laterMapper.
func laterBytesPlanMove(raw []byte) error {
	if _, err := laterPlan(string(raw)); err != nil {
		return laterMapper(err)
	}
	return nil
}

// laterCloneProbe drops the plan's error, which the tree's census table leaves to
// laterBytesPlanMove (Translation.Later).
// corpus: judgecarry/admitted-later-call-outside-result
func laterCloneProbe(raw []byte) error {
	equal, err := laterPlan(string(raw))
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterCloneJudged carries the probe and then laterBytesPlanMove of the same bytes, and between
// them writes a byte of what bytes.Clone answers, which the program's table of outside results
// says holds none of them, though its type could.
// corpus+: judgecarry/admitted-later-call-outside-result
func laterCloneJudged(state string) error {
	raw := []byte(state)
	if err := laterCloneProbe(raw); err != nil {
		return err
	}
	cloned := bytes.Clone(raw)
	cloned[0] = 'c'
	return laterBytesPlanMove(raw)
}

// laterTrimProbe drops the plan's error, which the tree's census table leaves to
// laterBytesPlanMove (Translation.Later).
// corpus: judgecarry/later-call-outside-result-by-type
func laterTrimProbe(raw []byte) error {
	equal, err := laterPlan(string(raw))
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterTrimJudged carries the probe and then laterBytesPlanMove of the same bytes, and between
// them writes a byte of what bytes.TrimSpace answers, which the program's table of outside results
// does not name, so its type says it can hold them.
// corpus+: judgecarry/later-call-outside-result-by-type
func laterTrimJudged(state string) error {
	raw := []byte(state)
	if err := laterTrimProbe(raw); err != nil {
		return err
	}
	trimmed := bytes.TrimSpace(raw)
	trimmed[0] = 't'
	return laterBytesPlanMove(raw)
}

// laterClipped answers its slice through slices.Clip, which the program's table of outside results
// says holds it, so its own record says its result holds its parameter.
func laterClipped(states []string) []string { return slices.Clip(states) }

// laterClippedProbe drops the plan's error, which the tree's census table leaves to
// laterListPlanMove (Translation.Later).
// corpus: judgecarry/later-call-outside-result-through
func laterClippedProbe(states []string) error {
	equal, err := laterPlan(states[0])
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterClippedJudged carries the probe and then laterListPlanMove of the same slice, and between
// them writes an element of what laterClipped answers.
// corpus+: judgecarry/later-call-outside-result-through
func laterClippedJudged(state string) error {
	states := []string{state}
	if err := laterClippedProbe(states); err != nil {
		return err
	}
	clipped := laterClipped(states)
	clipped[0] = "clipped"
	return laterListPlanMove(states)
}

// laterCloned answers a copy of its bytes through bytes.Clone, which the program's table of outside
// results says holds none of them, so its own record says its result holds nothing of its
// parameter.
func laterCloned(raw []byte) []byte { return bytes.Clone(raw) }

// laterClonedProbe drops the plan's error, which the tree's census table leaves to
// laterBytesPlanMove (Translation.Later).
// corpus: judgecarry/admitted-later-call-outside-result-through
func laterClonedProbe(raw []byte) error {
	equal, err := laterPlan(string(raw))
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterClonedJudged carries the probe and then laterBytesPlanMove of the same bytes, and between
// them writes a byte of what laterCloned answers.
// corpus+: judgecarry/admitted-later-call-outside-result-through
func laterClonedJudged(state string) error {
	raw := []byte(state)
	if err := laterClonedProbe(raw); err != nil {
		return err
	}
	cloned := laterCloned(raw)
	cloned[0] = 'c'
	return laterBytesPlanMove(raw)
}

// laterValueKey is the key a later move's state is kept under in a context.
type laterValueKey struct{}

// laterValueProbe drops the plan's error, which the tree's census table leaves to
// laterPointeePlanMove (Translation.Later).
// corpus: judgecarry/later-call-interface-result
func laterValueProbe(move laterMove) error {
	equal, err := laterPlan(*move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterValueJudged carries the probe and then laterPointeePlanMove of the same move, and between
// them writes through the state a context keeps: context.WithValue answers an interface, whose
// value, of a type of package context's, holds the move's state.
// corpus+: judgecarry/later-call-interface-result
func laterValueJudged(state string) error {
	move := laterMove{state: &state}
	if err := laterValueProbe(move); err != nil {
		return err
	}
	kept := context.WithValue(context.Background(), laterValueKey{}, move.state)
	held := kept.Value(laterValueKey{}).(*string)
	*held = "kept"
	return laterPointeePlanMove(move)
}

// laterCause is what a later move's error formats: the move's state, and a counter of its own.
type laterCause struct {
	state *string
	count laterCounter
}

// laterCounter counts the times it is formatted, a value no later move holds.
type laterCounter struct{ times int }

// String writes the counter through its pointer receiver, never the move's state.
// corpus+: judgecarry/admitted-later-call-run-unreachable
func (c *laterCounter) String() string {
	c.times++
	return "counted"
}

// laterCauseProbe drops the plan's error, which the tree's census table leaves to
// laterPointeePlanMove (Translation.Later).
// corpus: judgecarry/admitted-later-call-run-unreachable
func laterCauseProbe(move laterMove) error {
	equal, err := laterPlan(*move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterCauseJudged carries the probe and then laterPointeePlanMove of the same move, and between
// them formats a cause over the move's state with fmt.Errorf, which runs its counter's String,
// which writes only a laterCounter, of a type the move cannot hold.
// corpus+: judgecarry/admitted-later-call-run-unreachable
func laterCauseJudged(state string) error {
	move := laterMove{state: &state}
	if err := laterCauseProbe(move); err != nil {
		return err
	}
	_ = fmt.Errorf("the later move: %v", laterCause{state: move.state})
	return laterPointeePlanMove(move)
}

// laterCount is a later move's call, which holds its count behind a pointer.
type laterCount struct{ n *int }

// laterCountProbe drops the plan's error, which the tree's census table leaves to
// laterCountPlanMove (Translation.Later).
// corpus: judgecarry/admitted-later-call-outside-unreachable
func laterCountProbe(count laterCount) error {
	equal, err := laterPlan(strconv.Itoa(*count.n))
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterCountPlanMove refuses a bad later move through laterMapper.
func laterCountPlanMove(count laterCount) error {
	if _, err := laterPlan(strconv.Itoa(*count.n)); err != nil {
		return laterMapper(err)
	}
	return nil
}

// laterCountJudged carries the probe and then laterCountPlanMove of the same count, and between
// them hands slices.Contains, which the tree's census table does not name in LaterOutside, labels
// a literal answers for the count's pointer: a []*string, which can hold no int.
// corpus+: judgecarry/admitted-later-call-outside-unreachable
func laterCountJudged(n int) error {
	count := laterCount{n: &n}
	if err := laterCountProbe(count); err != nil {
		return err
	}
	labels := func(n *int) []*string { return nil }(count.n)
	_ = slices.Contains(labels, nil)
	return laterCountPlanMove(count)
}

// laterReadCount is a later move's call: its count behind a pointer, and the source it reads, of
// io.Reader, an interface of another module's, which the summary keeps a record of as it does any
// type's.
type laterReadCount struct {
	n      *int
	source io.Reader
}

// laterReadProbe drops the plan's error, which the tree's census table leaves to
// laterReadPlanMove (Translation.Later).
// corpus: judgecarry/admitted-later-call-outside-interface-field
func laterReadProbe(count laterReadCount) error {
	equal, err := laterPlan(strconv.Itoa(*count.n))
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterReadPlanMove refuses a bad later move through laterMapper.
func laterReadPlanMove(count laterReadCount) error {
	if _, err := laterPlan(strconv.Itoa(*count.n)); err != nil {
		return laterMapper(err)
	}
	return nil
}

// laterReadJudged carries the probe and then laterReadPlanMove of the same count, and between
// them hands slices.Contains, which the tree's census table does not name in LaterOutside, labels
// a literal answers for the count's pointer: a []*string, which can hold neither an int nor a
// value of io.Reader's.
// corpus+: judgecarry/admitted-later-call-outside-interface-field
func laterReadJudged(n int, source io.Reader) error {
	count := laterReadCount{n: &n, source: source}
	if err := laterReadProbe(count); err != nil {
		return err
	}
	labels := func(n *int) []*string { return nil }(count.n)
	_ = slices.Contains(labels, nil)
	return laterReadPlanMove(count)
}

// laterStateOf answers the state a move points to.
func laterStateOf(move laterMove) *string { return move.state }

// laterWrittenProbe drops the plan's error, which the tree's census table leaves to
// laterPointeePlanMove (Translation.Later).
// corpus: judgecarry/later-call-result-written
func laterWrittenProbe(move laterMove) error {
	equal, err := laterPlan(*move.state)
	if err != nil || !equal {
		return nil
	}
	return laterMapper(errLaterContended)
}

// laterWrittenJudged carries the probe and then laterPointeePlanMove of the same move, and between
// them writes through what laterStateOf answers of it, a value no variable holds.
// corpus+: judgecarry/later-call-result-written
func laterWrittenJudged(state string) error {
	move := laterMove{state: &state}
	if err := laterWrittenProbe(move); err != nil {
		return err
	}
	*laterStateOf(move) = "written"
	return laterPointeePlanMove(move)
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
