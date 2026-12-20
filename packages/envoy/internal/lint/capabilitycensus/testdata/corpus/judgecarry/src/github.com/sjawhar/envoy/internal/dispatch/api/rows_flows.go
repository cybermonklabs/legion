package api

import (
	"errors"
	"log/slog"
	"net/http"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// errCodeRefused is the handler's answer where scopeCode answers a code.
var errCodeRefused = errors.New("the step's code refuses it")

// lastRefusal is the last error packageVarJudged met.
var lastRefusal error

func (s *server) handleFlows(w http.ResponseWriter, r *http.Request) {
	if !scopeCode(r.Method).IsZero() {
		s.writeHandlerError(w, r, errCodeRefused)
		return
	}
	if refusal := concreteRefusal(r.Method); refusal != nil {
		s.writeHandlerError(w, r, refusal)
		return
	}
	for _, err := range []error{
		joinedRefusal(r.Method),
		asRefusal(r.Method),
		isOtherRefusal(r.Method),
		assignedRefusal(r.Method),
		bareRefusal(r.Method),
		flowChecker{}.refusal(r.Method),
		closedRule{}.refuses(r.Method),
		sentRefusal(r.Method),
		fieldRefusal(r.Method),
		packageVarRefusal(r.Method),
		pointerRefusal(r.Method),
		closureRefusal(r.Method),
		assertedRefusal(r.Method),
		switchedRefusal(r.Method),
		panickedRefusal(r.Method),
		goVariableRefusal(r.Method),
		goChannelRefusal(r.Method),
		waitGroupRefusal(r.Method),
		loggedRefusal(r.Method),
	} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

func (s *server) judgeFlows(input string) (*ruleAtCall, error) {
	if err := joinedJudged(input); err != nil {
		return nil, err
	}
	if err := asJudged(input); err != nil {
		return nil, err
	}
	if err := isOtherJudged(input); err != nil {
		return nil, err
	}
	if err := assignedJudged(input); err != nil {
		return nil, err
	}
	if err := bareJudged(input); err != nil {
		return nil, err
	}
	if err := methodValueJudged(input); err != nil {
		return nil, err
	}
	if err := interfaceJudged(closedRule{}, input); err != nil {
		return nil, err
	}
	if err := sentJudged(input); err != nil {
		return nil, err
	}
	if err := fieldJudged(input); err != nil {
		return nil, err
	}
	if err := packageVarJudged(input); err != nil {
		return nil, err
	}
	if err := pointerJudged(input); err != nil {
		return nil, err
	}
	if err := closureJudged(input); err != nil {
		return nil, err
	}
	if err := assertedJudged(input); err != nil {
		return nil, err
	}
	if err := switchedJudged(input); err != nil {
		return nil, err
	}
	if err := panickedJudged(input); err != nil {
		return nil, err
	}
	if err := goVariableJudged(input); err != nil {
		return nil, err
	}
	if err := goChannelJudged(input); err != nil {
		return nil, err
	}
	if err := waitGroupJudged(input); err != nil {
		return nil, err
	}
	if err := concreteJudged(input); err != nil {
		return nil, err
	}
	if err := loggedJudged(input); err != nil {
		return nil, err
	}
	if err := codeJudged(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// joinedJudged returns the rule's error joined with its own.
// corpus+: judgecarry/errors-join
func joinedJudged(state string) error {
	if err := joinedRefusal(state); err != nil {
		return errors.Join(err, errStepUnplanned)
	}
	return nil
}

// corpus: judgecarry/errors-join
func joinedRefusal(state string) error {
	if state == "claimed" {
		return errorf(apicode.IssueClaimed, "another session claimed the issue")
	}
	return nil
}

// asJudged returns the refusal errors.As finds in the rule's error.
// corpus+: judgecarry/errors-as-return
func asJudged(state string) error {
	var refusal *apiError
	if err := asRefusal(state); errors.As(err, &refusal) {
		return refusal
	}
	return nil
}

// corpus: judgecarry/errors-as-return
func asRefusal(state string) error {
	if state == "closed" {
		return errorf(apicode.IssueClosed, "the issue is closed")
	}
	return nil
}

// isOtherJudged returns another error where errors.Is matches the rule's error.
// corpus+: judgecarry/errors-is-return-other
func isOtherJudged(state string) error {
	err := isOtherRefusal(state)
	if errors.Is(err, errRowGone) {
		return errStepUnplanned
	}
	if err != nil {
		return err
	}
	return nil
}

// corpus: judgecarry/errors-is-return-other
func isOtherRefusal(state string) error {
	switch state {
	case "gone":
		return errRowGone
	case "retired":
		return errorf(apicode.DocumentRetired, "the document is retired")
	}
	return nil
}

// assignedJudged assigns the rule's error to another local and returns that.
// corpus+: judgecarry/assign-then-return
func assignedJudged(state string) error {
	err := assignedRefusal(state)
	kept := err
	return kept
}

// corpus: judgecarry/assign-then-return
func assignedRefusal(state string) error {
	if state == "foreign" {
		return errorf(apicode.ProjectScope, "the write names another project")
	}
	return nil
}

// bareJudged assigns the rule's error to its named result and returns bare.
// corpus+: judgecarry/bare-return
func bareJudged(state string) (err error) {
	err = bareRefusal(state)
	return
}

// corpus: judgecarry/bare-return
func bareRefusal(state string) error {
	if state == "contended" {
		return errorf(apicode.ParentContended, "the parent's status changes under this write")
	}
	return nil
}

// flowChecker holds a rule as a method.
type flowChecker struct{}

// methodValueJudged calls the rule through a method value and returns its error.
// corpus: judgecarry/method-value
func methodValueJudged(state string) error {
	check := flowChecker{}.refusal
	return check(state)
}

// corpus+: judgecarry/method-value
func (flowChecker) refusal(state string) error {
	if state == "stale" {
		return errorf(apicode.PreconditionFailed, "the precondition no longer holds")
	}
	return nil
}

// stateRule is a rule a judge runs through an interface.
type stateRule interface {
	refuses(state string) error
}

// closedRule is the one stateRule of the closure.
type closedRule struct{}

// interfaceJudged calls the rule through its interface and returns its error.
func interfaceJudged(rule stateRule, state string) error {
	return rule.refuses(state)
}

// corpus: judgecarry/admitted-interface-call
func (closedRule) refuses(state string) error {
	if state == "closed" {
		return errorf(apicode.IssueClosed, "the issue is closed")
	}
	return nil
}

// sentJudged sends the rule's error on a channel and returns what it receives.
// corpus+: judgecarry/channel-send
func sentJudged(state string) error {
	failures := make(chan error, 1)
	failures <- sentRefusal(state)
	return <-failures
}

// corpus: judgecarry/channel-send
func sentRefusal(state string) error {
	if state == "unanchored" {
		return errorf(apicode.AnchorMissing, "the anchor's mark is gone")
	}
	return nil
}

// stepRecord keeps the error of the rule its check runs.
type stepRecord struct {
	failed error
}

// check stores the rule's error in its receiver's field.
// corpus+: judgecarry/receiver-field
func (record *stepRecord) check(state string) {
	record.failed = fieldRefusal(state)
}

// fieldJudged returns the field check stores.
// corpus+: judgecarry/receiver-field
func fieldJudged(state string) error {
	record := &stepRecord{}
	record.check(state)
	return record.failed
}

// corpus: judgecarry/receiver-field
func fieldRefusal(state string) error {
	if state == "existing" {
		return errorf(apicode.ProjectExists, "the project exists")
	}
	return nil
}

// packageVarJudged stores the rule's error in a package variable and returns that.
// corpus+: judgecarry/package-variable
func packageVarJudged(state string) error {
	lastRefusal = packageVarRefusal(state)
	return lastRefusal
}

// corpus: judgecarry/package-variable
func packageVarRefusal(state string) error {
	if state == "impersonated" {
		return errorf(apicode.ActorSessionMismatch, "the step names another session")
	}
	return nil
}

// pointerJudged returns the error storeRefusal writes through its pointer.
// corpus+: judgecarry/pointer-parameter
func pointerJudged(state string) error {
	var err error
	storeRefusal(&err, state)
	return err
}

// storeRefusal writes the rule's error through the pointer it is given.
// corpus+: judgecarry/pointer-parameter
func storeRefusal(into *error, state string) {
	*into = pointerRefusal(state)
}

// corpus: judgecarry/pointer-parameter
func pointerRefusal(state string) error {
	if state == "unschematic" {
		return errorf(apicode.DocSchema, "the document's schema refuses the write")
	}
	return nil
}

// laterRefusal answers a function that answers the rule's error.
// corpus+: judgecarry/returned-closure
func laterRefusal(state string) func() error {
	err := closureRefusal(state)
	return func() error { return err }
}

// closureJudged calls the function laterRefusal answers and returns its error.
// corpus+: judgecarry/returned-closure
func closureJudged(state string) error {
	return laterRefusal(state)()
}

// corpus: judgecarry/returned-closure
func closureRefusal(state string) error {
	if state == "claimed" {
		return errorf(apicode.IssueClaimed, "another session claimed the issue")
	}
	return nil
}

// assertedJudged returns the rule's error where a type assertion finds a refusal in it.
// corpus+: judgecarry/type-assertion
func assertedJudged(state string) error {
	if refusal, ok := assertedRefusal(state).(*apiError); ok {
		return refusal
	}
	return nil
}

// corpus: judgecarry/type-assertion
func assertedRefusal(state string) error {
	if state == "closed" {
		return errorf(apicode.IssueClosed, "the issue is closed")
	}
	return nil
}

// switchedJudged returns the rule's error where a type switch finds a refusal in it.
// corpus+: judgecarry/type-switch
func switchedJudged(state string) error {
	switch refusal := switchedRefusal(state).(type) {
	case *apiError:
		return refusal
	}
	return nil
}

// corpus: judgecarry/type-switch
func switchedRefusal(state string) error {
	if state == "foreign" {
		return errorf(apicode.ProjectScope, "the write names another project")
	}
	return nil
}

// panickedJudged panics with the rule's error.
// corpus+: judgecarry/panic
func panickedJudged(state string) error {
	if err := panickedRefusal(state); err != nil {
		panic(err)
	}
	return nil
}

// corpus: judgecarry/panic
func panickedRefusal(state string) error {
	if state == "retired" {
		return errorf(apicode.DocumentRetired, "the document is retired")
	}
	return nil
}

// goVariableJudged runs the rule in a go statement that assigns its error to a captured local.
// corpus+: judgecarry/go-captured-variable
func goVariableJudged(state string) error {
	var err error
	var wait sync.WaitGroup
	wait.Add(1)
	go func() {
		defer wait.Done()
		err = goVariableRefusal(state)
	}()
	wait.Wait()
	return err
}

// corpus: judgecarry/go-captured-variable
func goVariableRefusal(state string) error {
	if state == "stale" {
		return errorf(apicode.PreconditionFailed, "the precondition no longer holds")
	}
	return nil
}

// goChannelJudged runs the rule in a go statement that sends its error on a channel.
// corpus+: judgecarry/go-channel
func goChannelJudged(state string) error {
	failures := make(chan error, 1)
	go func() { failures <- goChannelRefusal(state) }()
	return <-failures
}

// corpus: judgecarry/go-channel
func goChannelRefusal(state string) error {
	if state == "contended" {
		return errorf(apicode.ParentContended, "the parent's status changes under this write")
	}
	return nil
}

// waitGroupJudged runs the rule in sync.WaitGroup.Go, which sends its error on a channel.
// corpus+: judgecarry/waitgroup-go
func waitGroupJudged(state string) error {
	failures := make(chan error, 1)
	var wait sync.WaitGroup
	wait.Go(func() { failures <- waitGroupRefusal(state) })
	wait.Wait()
	return <-failures
}

// corpus: judgecarry/waitgroup-go
func waitGroupRefusal(state string) error {
	if state == "unanchored" {
		return errorf(apicode.AnchorMissing, "the anchor's mark is gone")
	}
	return nil
}

// concreteJudged returns the refusal storeConcrete writes through its pointer.
// corpus+: judgecarry/concrete-error-through-pointer
func concreteJudged(state string) error {
	var refusal *apiError
	storeConcrete(&refusal, state)
	if refusal != nil {
		return refusal
	}
	return nil
}

// storeConcrete writes the rule's refusal through the pointer it is given.
// corpus+: judgecarry/concrete-error-through-pointer
func storeConcrete(into **apiError, state string) {
	*into = concreteRefusal(state)
}

// The rule answers the concrete error type *apiError.
// corpus: judgecarry/concrete-error-through-pointer
func concreteRefusal(state string) *apiError {
	if state == "existing" {
		return errorf(apicode.ProjectExists, "the project exists")
	}
	return nil
}

// loggedJudged logs the rule's error and answers nil, in no Drops function.
// corpus+: judgecarry/log-then-drop
func loggedJudged(state string) error {
	if err := loggedRefusal(state); err != nil {
		slog.Warn("the rule refused, and the judge goes on", "err", err)
	}
	return nil
}

// corpus: judgecarry/log-then-drop
func loggedRefusal(state string) error {
	if state == "impersonated" {
		return errorf(apicode.ActorSessionMismatch, "the step names another session")
	}
	return nil
}

// codeJudged answers its own error where the rule answers a code, and returns no code.
// corpus+: judgecarry/returned-code
func codeJudged(state string) error {
	if code := scopeCode(state); !code.IsZero() {
		return errStepUnplanned
	}
	return nil
}

// The rule answers its refusal's code as an apicode.Code.
// corpus: judgecarry/returned-code
func scopeCode(project string) apicode.Code {
	if project == "foreign" {
		return errorf(apicode.ProjectScope, "the write names another project").code
	}
	return apicode.Code{}
}
