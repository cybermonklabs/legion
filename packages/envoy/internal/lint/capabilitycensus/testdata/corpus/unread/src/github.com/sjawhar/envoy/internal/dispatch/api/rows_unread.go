package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// Each route's handler runs one row's form and writes its error; each judge carries what it calls
// in an admitted form.

func (s *server) handleFuncFromMap(w http.ResponseWriter, r *http.Request) {
	if err := checkFromMap(r.Header.Get("Kind"), r.Header.Get("State")); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
}

func (s *server) judgeFuncFromMap(input string) (*ruleAtCall, error) {
	if err := refuseMapped(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// mapRules holds the rule a write of each kind runs.
var mapRules = map[string]func(string) error{"closed": refuseMapped}

// corpus: unread/ow30-func-from-map
// It runs its rule through a func value read from a map.
func checkFromMap(kind, state string) error {
	if rule, ok := mapRules[kind]; ok {
		return rule(state)
	}
	return nil
}

func refuseMapped(state string) error {
	if state == "closed" {
		return errorf(apicode.IssueClosed, "the issue is closed")
	}
	return nil
}

func (s *server) handleInterfaceMethod(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Closed") != "" {
		var refuser closedRefuser = closedCheck{}
		if err := refuser.Refuse(r.Header.Get("State")); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

func (s *server) judgeInterfaceMethod(input string) (*ruleAtCall, error) { return nil, nil }

// closedRefuser is a rule a write runs through an interface.
type closedRefuser interface{ Refuse(state string) error }

type closedCheck struct{}

// corpus: unread/ow31-interface-method
// It makes a refusal on every call, and the handler reaches it through closedRefuser.
func (closedCheck) Refuse(state string) error {
	return errorf(apicode.IssueClosed, "the issue is closed (%s)", state)
}

func (s *server) handleThreeHelpers(w http.ResponseWriter, r *http.Request) {
	if err := refuseThreeDeep(r.Header.Get("Project")); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
}

func (s *server) judgeThreeHelpers(input string) (*ruleAtCall, error) { return nil, nil }

// corpus: unread/ow32-three-helpers
// It passes its code through three helpers to errorf.
func refuseThreeDeep(project string) error {
	if project == "foreign" {
		return passCodeA(apicode.ProjectScope)
	}
	return nil
}

func passCodeA(code apicode.Code) error { return passCodeB(code) }

func passCodeB(code apicode.Code) error { return passCodeC(code) }

func passCodeC(code apicode.Code) error { return errorf(code, "the write names another project") }

func (s *server) handleMethodValue(w http.ResponseWriter, r *http.Request) {
	if err := s.checkMethodValue(r.Header.Get("State")); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
}

func (s *server) judgeMethodValue(input string) (*ruleAtCall, error) {
	if err := s.refuseClaimedValue(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// corpus: unread/method-value
// It runs its rule through a method value.
func (s *server) checkMethodValue(state string) error {
	check := s.refuseClaimedValue
	return check(state)
}

func (s *server) refuseClaimedValue(state string) error {
	if state == "claimed" {
		return errorf(apicode.IssueClaimed, "another session claimed this issue")
	}
	return nil
}

func (s *server) handleGenericInstantiation(w http.ResponseWriter, r *http.Request) {
	if err := checkGeneric(r.Header.Get("State")); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
}

func (s *server) judgeGenericInstantiation(input string) (*ruleAtCall, error) {
	if err := checkGeneric(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// corpus: unread/generic-instantiation
// It runs a rule a generic function makes, instantiated.
func checkGeneric(state string) error {
	return refuseGeneric[string](state)
}

func refuseGeneric[T ~string](state T) error {
	if state == "closed" {
		return errorf(apicode.IssueClosed, "the issue is closed")
	}
	return nil
}

func (s *server) handleWaitGroup(w http.ResponseWriter, r *http.Request) {
	if err := refuseInWaitGroup(r.Header.Get("State")); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
}

func (s *server) judgeWaitGroup(input string) (*ruleAtCall, error) { return nil, nil }

// corpus: unread/wg-go
// It makes its refusal in a function its WaitGroup's Go runs, and returns it after Wait.
func refuseInWaitGroup(state string) error {
	var refused error
	var group sync.WaitGroup
	group.Go(func() {
		if state == "archived" {
			refused = errorf(apicode.IssueClosed, "the issue is archived")
		}
	})
	group.Wait()
	return refused
}

func (s *server) handleGoroutineChannel(w http.ResponseWriter, r *http.Request) {
	state := r.Header.Get("State")
	refused := make(chan error, 1)
	go func() { refused <- refuseInGoroutine(state) }()
	if err := <-refused; err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
}

func (s *server) judgeGoroutineChannel(input string) (*ruleAtCall, error) { return nil, nil }

// corpus: unread/goroutine-channel
// The handler runs it in a go statement and receives its error from a channel.
func refuseInGoroutine(state string) error {
	if state == "retired" {
		return errorf(apicode.DocumentRetired, "the document is retired")
	}
	return nil
}

func (s *server) handleJudgeUnfollowed(w http.ResponseWriter, r *http.Request) {
	if err := refuseHeldIssue(r.Header.Get("Holder")); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
}

// targetReads are the reads a judge runs for a step's target, by the target's kind.
var targetReads = map[string]func(string) error{"issue": readIssueTarget}

func readIssueTarget(key string) error {
	if key == "" {
		return errors.New("the step names no issue")
	}
	return nil
}

// corpus: unread/judge-walk-unfollowed
// It calls a read through a func value read from a map.
func (s *server) judgeTargetRead(input string) (*ruleAtCall, error) {
	if err := refuseHeldIssue(input); err != nil {
		return nil, err
	}
	read, ok := targetReads["issue"]
	if !ok {
		return nil, nil
	}
	if err := read(input); err != nil {
		return nil, err
	}
	return nil, nil
}

func refuseHeldIssue(holder string) error {
	if holder != "" {
		return errorf(apicode.IssueClaimed, "another session holds this issue")
	}
	return nil
}

func (s *server) handleChannelFunc(w http.ResponseWriter, r *http.Request) {
	if err := checkFromChannel(r.Header.Get("State")); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
}

func (s *server) judgeChannelFunc(input string) (*ruleAtCall, error) {
	if err := refuseReceived(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// corpus: unread/write-walk-unfollowed
// It runs its rule through a func value received from a channel.
func checkFromChannel(state string) error {
	checks := make(chan func(string) error, 1)
	checks <- refuseReceived
	check := <-checks
	return check(state)
}

func refuseReceived(state string) error {
	if state == "contended" {
		return errorf(apicode.ParentContended, "another write holds the parent")
	}
	return nil
}

func (s *server) handleParamNamed(w http.ResponseWriter, r *http.Request) {
	if err := applyCheck(refuseCallback, r.Header.Get("State")); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
}

func (s *server) judgeParamNamed(input string) (*ruleAtCall, error) {
	if err := refuseCallback(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// corpus: unread/admitted-param-callback
// Its one caller passes a named function to check.
func applyCheck(check func(string) error, state string) error {
	return check(state)
}

func refuseCallback(state string) error {
	if state == "missing-anchor" {
		return errorf(apicode.AnchorMissing, "the anchor is gone")
	}
	return nil
}

// paramChecks are the rules a write of each kind passes to applyUnnamedCheck.
var paramChecks = map[string]func(string) error{"precondition": refuseUnnamedCallback}

func (s *server) handleParamUnnamed(w http.ResponseWriter, r *http.Request) {
	if err := applyUnnamedCheck(paramChecks[r.Header.Get("Kind")], r.Header.Get("State")); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
}

func (s *server) judgeParamUnnamed(input string) (*ruleAtCall, error) {
	if err := refuseUnnamedCallback(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// corpus: unread/param-callback-unnamed
// Its one caller passes check a func value read from a map, which names no function.
func applyUnnamedCheck(check func(string) error, state string) error {
	return check(state)
}

func refuseUnnamedCallback(state string) error {
	if state == "stale" {
		return errorf(apicode.PreconditionFailed, "the write's precondition no longer holds")
	}
	return nil
}

func (s *server) handleParamVariable(w http.ResponseWriter, r *http.Request) {
	check := refuseVariableCallback
	if err := applyVariableCheck(check, r.Header.Get("State")); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
}

func (s *server) judgeParamVariable(input string) (*ruleAtCall, error) {
	if err := refuseVariableCallback(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// corpus: unread/param-callback-variable
// Its one caller passes check a local variable.
func applyVariableCheck(check func(string) error, state string) error {
	return check(state)
}

func refuseVariableCallback(state string) error {
	if state == "taken" {
		return errorf(apicode.ProjectExists, "the project exists")
	}
	return nil
}

func (s *server) handleParamLocalLiteral(w http.ResponseWriter, r *http.Request) {
	check := func(state string) error { return refuseLocalLiteralCallback(state) }
	if err := applyLocalLiteralCheck(check, r.Header.Get("State")); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
}

func (s *server) judgeParamLocalLiteral(input string) (*ruleAtCall, error) {
	if err := refuseLocalLiteralCallback(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// corpus: unread/admitted-param-callback-local-literal
// Its one caller passes check a local variable whose one store is a function literal.
func applyLocalLiteralCheck(check func(string) error, state string) error {
	return check(state)
}

func refuseLocalLiteralCallback(state string) error {
	if state == "stale" {
		return errorf(apicode.PreconditionFailed, "the write's precondition no longer holds")
	}
	return nil
}

func (s *server) handleParamReturnedClosure(w http.ResponseWriter, r *http.Request) {
	var check func(string) error
	if r.Header.Get("Kind") != "" {
		check = returnedCheckOf(r.Header.Get("Kind"))
	}
	if err := applyReturnedClosureCheck(check, r.Header.Get("State")); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
}

func (s *server) judgeParamReturnedClosure(input string) (*ruleAtCall, error) {
	if err := refuseReturnedCallback(input); err != nil {
		return nil, err
	}
	return nil, nil
}

func returnedCheckOf(kind string) func(string) error {
	if kind == "any" {
		return func(string) error { return nil }
	}
	return func(state string) error { return refuseReturnedCallback(state) }
}

// corpus: unread/admitted-param-callback-local-returned-closure
// Its one caller passes check a local variable that holds nil or the closure a call returns.
func applyReturnedClosureCheck(check func(string) error, state string) error {
	if check == nil {
		return nil
	}
	return check(state)
}

func refuseReturnedCallback(state string) error {
	if state == "anchorless" {
		return errorf(apicode.AnchorMissing, "the anchor is gone")
	}
	return nil
}

func (s *server) handleParamReturnedNamed(w http.ResponseWriter, r *http.Request) {
	check := namedCheckOf()
	if err := applyReturnedNamedCheck(check, r.Header.Get("State")); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
}

func (s *server) judgeParamReturnedNamed(input string) (*ruleAtCall, error) {
	if err := refuseNamedReturnCallback(input); err != nil {
		return nil, err
	}
	return nil, nil
}

func namedCheckOf() func(string) error {
	return refuseNamedReturnCallback
}

// corpus: unread/param-callback-local-returned-named
// Its one caller passes check a local variable that holds the named function a call returns.
func applyReturnedNamedCheck(check func(string) error, state string) error {
	return check(state)
}

func refuseNamedReturnCallback(state string) error {
	if state == "retired" {
		return errorf(apicode.DocumentRetired, "the document is retired")
	}
	return nil
}

func (s *server) handleIsMethod(w http.ResponseWriter, r *http.Request) {
	if err := refuseLocked(r.Header.Get("Holder")); err != nil {
		s.writeLockError(w, r, err)
		return
	}
}

func (s *server) judgeIsMethod(input string) (*ruleAtCall, error) {
	if err := refuseLocked(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// lockedPrefix begins the message of every lock error.
const lockedPrefix = "locked: "

// errIssueLocked is the lock a write meets, which writeLockError answers with ISSUE_CLAIMED.
var errIssueLocked = errors.New(lockedPrefix + "the issue")

// writeLockError answers errIssueLocked, and any other error as writeHandlerError does.
func (s *server) writeLockError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errIssueLocked) {
		writeError(w, r, apicode.IssueClaimed, err.Error())
		return
	}
	s.writeHandlerError(w, r, err)
}

// lockError is a lock another session holds.
type lockError struct{ holder string }

func (e *lockError) Error() string { return lockedPrefix + e.holder }

// corpus: unread/is-method
// It matches errIssueLocked by the text of the target's message.
func (e *lockError) Is(target error) bool {
	return target != nil && strings.HasPrefix(target.Error(), lockedPrefix)
}

func refuseLocked(holder string) error {
	if holder != "" {
		return &lockError{holder: holder}
	}
	return nil
}

func (s *server) handleStoredVariable(w http.ResponseWriter, r *http.Request) {
	if err := checkStoredVariable(r.Header.Get("State")); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
}

func (s *server) judgeStoredVariable(input string) (*ruleAtCall, error) {
	if err := refuseLockDefault(input); err != nil {
		return nil, err
	}
	if err := refuseLockStrict(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// lockCheck is the lock rule a write runs: refuseLockDefault, or the one a deployment picks.
var lockCheck = refuseLockDefault

// lockChecks are the lock rules a deployment can pick, by name.
var lockChecks = map[string]func(string) error{"strict": refuseLockStrict}

// pickLockCheck sets the lock rule a deployment names.
func pickLockCheck(mode string) {
	lockCheck = lockChecks[mode]
}

// corpus: unread/stored-default-and-map
// It calls lockCheck, which holds a default and a value read from a map.
func checkStoredVariable(state string) error {
	return lockCheck(state)
}

func refuseLockDefault(state string) error {
	if state == "claimed" {
		return errorf(apicode.IssueClaimed, "another session claimed this issue")
	}
	return nil
}

func refuseLockStrict(state string) error {
	if state != "" {
		return errorf(apicode.IssueClaimed, "the issue is locked")
	}
	return nil
}

func (s *server) handleTestSeam(w http.ResponseWriter, r *http.Request) {
	if err := checkTestSeam(r.Header.Get("State")); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
}

func (s *server) judgeTestSeam(input string) (*ruleAtCall, error) { return nil, nil }

// lockHook is a hook only a test file of the package stores.
var lockHook func(string) error

// corpus: unread/admitted-test-seam
// It calls lockHook, which only a test file stores.
func checkTestSeam(state string) error {
	if lockHook != nil {
		return lockHook(state)
	}
	return nil
}

// DepsInput is what main wires into the server.
type DepsInput struct {
	ResolveWatchers  func(issue string) ([]string, error)
	ResolveReviewers func(issue string) ([]string, error)
}

// Deps is what the server calls of what main wires in.
type Deps struct {
	ResolveWatchers  func(issue string) ([]string, error)
	ResolveReviewers func(issue string) ([]string, error)
}

var serverDeps Deps

// Configure copies what main wires in.
func Configure(input DepsInput) {
	serverDeps = Deps{ResolveWatchers: input.ResolveWatchers, ResolveReviewers: input.ResolveReviewers}
}

// recipients are who a write would notify, and whether the list is known.
type recipients struct {
	Names []string
	Known bool
}

func (s *server) handleDepsUnnamed(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, http.StatusOK, watchersOf(r.Header.Get("Issue")))
}

func (s *server) judgeDepsUnnamed(input string) (*ruleAtCall, error) { return nil, nil }

// corpus: unread/deps-func-field-unnamed
// It calls a Deps field that only the copy from DepsInput stores, which the census table does not name.
func watchersOf(issue string) recipients {
	names, err := serverDeps.ResolveWatchers(issue)
	if err != nil {
		return recipients{}
	}
	return recipients{Names: names, Known: true}
}

func (s *server) handleDepsNamed(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, http.StatusOK, reviewersOf(r.Header.Get("Issue")))
}

func (s *server) judgeDepsNamed(input string) (*ruleAtCall, error) { return nil, nil }

// corpus: unread/admitted-deps-func-field-named
// It calls a Deps field that only the copy from DepsInput stores, which the census table names.
func reviewersOf(issue string) recipients {
	names, err := serverDeps.ResolveReviewers(issue)
	if err != nil {
		return recipients{}
	}
	return recipients{Names: names, Known: true}
}

func (s *server) handleInterfaceUnlisted(w http.ResponseWriter, r *http.Request) {
	if err := checkOracle(r.Context(), r.Header.Get("Issue")); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
}

func (s *server) judgeInterfaceUnlisted(input string) (*ruleAtCall, error) { return nil, nil }

// lockOracle answers who holds an issue's lock.
type lockOracle interface{ LockedBy(issue string) error }

type oracleKey struct{}

// corpus: unread/interface-unlisted
// It calls lockOracle, which no type of the module implements.
func checkOracle(ctx context.Context, issue string) error {
	oracle, ok := ctx.Value(oracleKey{}).(lockOracle)
	if !ok {
		return nil
	}
	return oracle.LockedBy(issue)
}

func (s *server) handleTypeParamMethod(w http.ResponseWriter, r *http.Request) {
	if err := checkTypeParam(stateRule(r.Header.Get("State"))); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
}

func (s *server) judgeTypeParamMethod(input string) (*ruleAtCall, error) {
	if err := checkTypeParam(stateRule(input)); err != nil {
		return nil, err
	}
	return nil, nil
}

// stateRule is a rule a write runs through a method of a type parameter.
type stateRule string

func (rule stateRule) Refuse() error {
	if rule == "closed" {
		return errorf(apicode.IssueClosed, "the issue is closed")
	}
	return nil
}

// corpus: unread/type-param-method
// It runs its rule through a method of its type parameter, which names no function in the
// generic body.
func checkTypeParam[R interface{ Refuse() error }](rule R) error {
	return rule.Refuse()
}
