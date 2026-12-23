package api

import (
	"net/http"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/carrystore"
	"github.com/sjawhar/envoy/internal/dispatch/carryunits"
)

func (s *server) handleDefers(w http.ResponseWriter, r *http.Request) {
	_, outcomeErr := claimOutcome(r.Method)
	for _, err := range []error{
		outcomeErr,
		closedIssueRefusal(r.Method),
		retiredRefusal(r.Method),
		contendedRefusal(r.Method),
		keptScopeRefusal(r.Method),
		aliasedOwnerRefusal(r.Method),
		aliasedPreconditionRefusal(r.Method),
		answeredRefusal(r.Method),
		forgottenDraftRefusal(r.Method),
		carrystore.Hold(r.Method),
		carryunits.DroppedClaim(r.Method),
		carryunits.TurnedClaim(r.Method),
	} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

// judgeDefers answers the step's outcome, which claimOutcome states last.
func (s *server) judgeDefers(input string) (stepOutcome, error) {
	if err := closedIssueRefusal(input); err != nil {
		return stepOutcome{}, err
	}
	if err := retiredRefusal(input); err != nil {
		return stepOutcome{}, err
	}
	if err := contendedRefusal(input); err != nil {
		return stepOutcome{}, err
	}
	if err := keptScopeRefusal(input); err != nil {
		return stepOutcome{}, err
	}
	if err := aliasedOwnerRefusal(input); err != nil {
		return stepOutcome{}, err
	}
	if err := aliasedPreconditionRefusal(input); err != nil {
		return stepOutcome{}, err
	}
	if err := answeredRefusal(input); err != nil {
		return stepOutcome{}, err
	}
	if err := forgottenDraftRefusal(input); err != nil {
		return stepOutcome{}, err
	}
	if err := carrystore.Hold(input); err != nil {
		return stepOutcome{}, err
	}
	if err := carrystore.Span(input); err != nil {
		return stepOutcome{}, err
	}
	if err := carrystore.Skip(input); err != nil {
		return stepOutcome{}, err
	}
	if err := carrystore.DropClaim(input); err != nil {
		return stepOutcome{}, err
	}
	if err := carrystore.TurnClaim(input); err != nil {
		return stepOutcome{}, err
	}
	return claimOutcome(input)
}

// stepOutcome is a check's outcome.
type stepOutcome struct {
	verdict string
}

// allow states the outcome allowed.
func (o *stepOutcome) allow() {
	o.verdict = "allowed"
}

// A deferred pointer-receiver method call on the named result outcome.
// corpus: judgecarry/defer-pointer-method-rewrites-result
func claimOutcome(state string) (outcome stepOutcome, err error) {
	defer outcome.allow()
	if state == "claimed" {
		return stepOutcome{verdict: "denied"}, errorf(apicode.IssueClaimed, "another session claimed the issue")
	}
	return stepOutcome{}, nil
}

// A deferred call of a local closure that clears the named result err.
// corpus: judgecarry/defer-captured-closure-rewrites-result
func closedIssueRefusal(state string) (err error) {
	forgive := func() { err = nil }
	defer forgive()
	if state == "closed" {
		return errorf(apicode.IssueClosed, "the issue is closed")
	}
	return nil
}

// A deferred sync.OnceFunc of a literal that clears the named result err.
// corpus: judgecarry/defer-oncefunc-rewrites-result
func retiredRefusal(state string) (err error) {
	forgive := sync.OnceFunc(func() { err = nil })
	defer forgive()
	if state == "retired" {
		return errorf(apicode.DocumentRetired, "the document is retired")
	}
	return nil
}

// A deferred static call whose argument is a literal that clears the named result err.
// corpus: judgecarry/defer-static-call-literal-arg
func contendedRefusal(state string) (err error) {
	defer runAfter(func() { err = nil })
	if state == "contended" {
		return errorf(apicode.ParentContended, "the parent's status changes under this write")
	}
	return nil
}

// runAfter runs then.
func runAfter(then func()) {
	then()
}

// withdraw takes its code off a refusal.
func withdraw(refusal *apiError) {
	refusal.code = apicode.Code{}
}

// A deferred call given the refusal the function returns.
// corpus: judgecarry/defer-mutates-returned-pointee
func keptScopeRefusal(project string) error {
	refusal := errorf(apicode.ProjectScope, "the write names project %s", project)
	defer withdraw(refusal)
	if project != "foreign" {
		return nil
	}
	return refusal
}

// A deferred call given the address of the refusal whose alias the function returns.
// corpus: judgecarry/defer-mutates-aliased-returned-pointee
func aliasedOwnerRefusal(owner string) error {
	refusal := *errorf(apicode.ActorSessionMismatch, "the step names owner %s", owner)
	kept := &refusal
	defer withdraw(&refusal)
	if owner != "another" {
		return nil
	}
	return kept
}

// A deferred call given an alias of the refusal the function returns.
// corpus: judgecarry/defer-mutates-pointee-through-alias
func aliasedPreconditionRefusal(state string) error {
	refusal := errorf(apicode.PreconditionFailed, "the precondition no longer holds")
	alias := refusal
	defer withdraw(alias)
	if state != "stale" {
		return nil
	}
	return refusal
}

// A deferred literal that clears the named result err.
// corpus: judgecarry/defer-clears-result
func answeredRefusal(state string) (err error) {
	defer func() {
		if err != nil && state == "answered" {
			err = nil
		}
	}()
	if state == "answered" {
		return errorf(apicode.IssueClosed, "the ask is answered")
	}
	return nil
}

// forget clears the error it is given the address of.
func forget(err *error) {
	*err = nil
}

// A deferred helper given the address of the named result err.
// corpus: judgecarry/defer-helper-rewrites-result
func forgottenDraftRefusal(state string) (err error) {
	defer forget(&err)
	if state == "draft" {
		return errorf(apicode.DocSchema, "a draft's schema refuses the write")
	}
	return nil
}
