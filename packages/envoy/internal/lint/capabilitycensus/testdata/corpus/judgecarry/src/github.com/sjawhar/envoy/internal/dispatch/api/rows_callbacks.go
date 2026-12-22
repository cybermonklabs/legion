package api

import (
	"net/http"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func (s *server) handleCallbacks(w http.ResponseWriter, r *http.Request) {
	for _, err := range []error{
		callbackDroppedRefusal(r.Method),
		callbackRefusal(r.Method),
		runPassedCheck(r.Method, writeOnlyRefusal),
		groupRefusal(r.Method),
		passedBeneathRefusal(r.Method),
		nestedDropRefusal(r.Method),
		otherDropRefusal(r.Method),
	} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

func (s *server) judgeCallbacks(input string) (*ruleAtCall, error) {
	if err := runCheckDropped(input, callbackDroppedRefusal); err != nil {
		return nil, err
	}
	if err := runCheck(input, callbackRefusal); err != nil {
		return nil, err
	}
	if err := runPassedCheck(input, judgedNothing); err != nil {
		return nil, err
	}
	if err := groupJudged(input); err != nil {
		return nil, err
	}
	_ = beneathDropped(input)
	_ = nestedDropOuter(input)
	if err := nestedDropRefusal(input); err != nil {
		return nil, err
	}
	_ = otherDropOuter(input)
	if err := otherDropRefusal(input + "/parent"); err != nil {
		return nil, err
	}
	return nil, nil
}

// nestedDropOuter answers what nestedDropHelper answers; the judge drops its result.
// corpus+: judgecarry/admitted-nested-drop
func nestedDropOuter(state string) error {
	return nestedDropHelper(state)
}

// nestedDropHelper drops the predicate's error for the argument nestedDropOuter hands it.
// corpus+: judgecarry/admitted-nested-drop
func nestedDropHelper(state string) error {
	_ = nestedDropRefusal(state)
	return nil
}

// The judge's dropped call of nestedDropOuter hands this predicate, beneath nestedDropHelper's
// drop, the judge's own input, with which the judge carries its own call of it: the census proves
// the two calls the same, so the drop loses no refusal the judge does not answer.
// corpus: judgecarry/admitted-nested-drop
func nestedDropRefusal(state string) error {
	if state == "locked" {
		return errorf(apicode.PreconditionFailed, "the issue is locked")
	}
	return nil
}

// otherDropOuter answers what otherDropHelper answers; the judge drops its result.
// corpus+: judgecarry/nested-drop-other-argument
func otherDropOuter(state string) error {
	return otherDropHelper(state)
}

// otherDropHelper drops the predicate's error for the judge's input.
// corpus+: judgecarry/nested-drop-other-argument
func otherDropHelper(state string) error {
	_ = otherDropRefusal(state)
	return nil
}

// The judge carries this predicate only for another argument than the one its dropped call of
// otherDropOuter hands it beneath otherDropHelper's drop, so the refusal the write answers for
// the judge's input is lost.
// corpus: judgecarry/nested-drop-other-argument
func otherDropRefusal(state string) error {
	if state == "locked" {
		return errorf(apicode.PreconditionFailed, "the issue is locked")
	}
	return nil
}

// runCheckDropped runs the check it is passed and binds its error to _.
// corpus+: judgecarry/callback-dropped
func runCheckDropped(state string, check func(string) error) error {
	_ = check(state)
	return nil
}

// corpus: judgecarry/callback-dropped
func callbackDroppedRefusal(state string) error {
	if state == "claimed" {
		return errorf(apicode.IssueClaimed, "another session claimed the issue")
	}
	return nil
}

// runCheck runs the check it is passed and returns its error.
func runCheck(state string, check func(string) error) error {
	return check(state)
}

// corpus: judgecarry/admitted-callback
func callbackRefusal(state string) error {
	if state == "closed" {
		return errorf(apicode.IssueClosed, "the issue is closed")
	}
	return nil
}

// beneathDropped drops beneathPasser's error, which carries what runCheck answers for the rule
// beneathPasser passes it.
// corpus+: judgecarry/callback-passed-beneath-dropped
func beneathDropped(state string) error {
	_ = beneathPasser(state)
	return nil
}

// beneathPasser passes the rule to runCheck, whose call of its check the judge carries where it
// passes callbackRefusal.
// corpus+: judgecarry/callback-passed-beneath-dropped
func beneathPasser(state string) error {
	return runCheck(state, passedBeneathRefusal)
}

// The judge passes this rule to runCheck only beneath calls whose errors it drops.
// corpus: judgecarry/callback-passed-beneath-dropped
func passedBeneathRefusal(state string) error {
	if state == "retired" {
		return errorf(apicode.DocumentRetired, "the document is retired")
	}
	return nil
}

// runPassedCheck runs the check its caller passes: the write passes writeOnlyRefusal, and the
// judge judgedNothing.
// corpus+: judgecarry/param-callback-judge-differs
func runPassedCheck(state string, check func(string) error) error {
	return check(state)
}

// judgedNothing is the check the judge passes runPassedCheck.
func judgedNothing(state string) error {
	return nil
}

// The write alone passes this rule to runPassedCheck.
// corpus: judgecarry/param-callback-judge-differs
func writeOnlyRefusal(state string) error {
	if state == "foreign" {
		return errorf(apicode.ProjectScope, "the write names another project")
	}
	return nil
}

// groupJudged runs the rule in an errgroup and binds what Wait answers to _.
// corpus+: judgecarry/errgroup-wait-dropped
func groupJudged(state string) error {
	var group errgroup.Group
	group.Go(func() error { return groupRefusal(state) })
	_ = group.Wait()
	return nil
}

// corpus: judgecarry/errgroup-wait-dropped
func groupRefusal(state string) error {
	if state == "stale" {
		return errorf(apicode.PreconditionFailed, "the precondition no longer holds")
	}
	return nil
}
