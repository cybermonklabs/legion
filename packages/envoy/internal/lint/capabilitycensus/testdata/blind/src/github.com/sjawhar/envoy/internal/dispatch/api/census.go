// Package api stands in for the server's package api: the forms the census reads a refusal by
// (apicode's codes, errorf, refusalPair, WriteJSON, writeError, a fixed-code writer,
// writeHandlerError and one forwarding writer listed as handlerErrorWriters lists them), the access
// predicate, ruleAtCallOf, three routes' handlers and routeLayers, and a rule of each shape and
// condition beneath them.
package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/plantdeep"
	"github.com/sjawhar/envoy/internal/dispatch/plantstore"
)

type queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) row
}

type row interface{ Scan(dest ...any) error }

type server struct {
	q     queryer
	store *plantstore.Store
}

type apiRoute struct{ Handler http.HandlerFunc }

type apiError struct {
	code    apicode.Code
	message string
}

func (e *apiError) Error() string { return e.message }

func errorf(code apicode.Code, format string, args ...any) *apiError {
	return &apiError{code: code, message: fmt.Sprintf(format, args...)}
}

func refusalPair(r *http.Request, code apicode.Code) (string, int) { return r.Method, 0 }

func WriteJSON(w http.ResponseWriter, status int, body any) { w.WriteHeader(status) }

func writeError(w http.ResponseWriter, r *http.Request, code apicode.Code, message string) {
	name, status := refusalPair(r, code)
	WriteJSON(w, status, name+message)
}

func refuseMissingScope(w http.ResponseWriter, r *http.Request, scope string) {
	writeError(w, r, apicode.OAuthScopeRequired, "this request needs the "+scope+" scope")
}

func missingScopeError(scope string) *apiError {
	return &apiError{code: apicode.OAuthScopeRequired, message: "this request needs the " + scope + " scope"}
}

func refusalWords[T error](err, sentinel error) (string, bool) {
	if !errors.Is(err, sentinel) {
		return "", false
	}
	var refusal T
	if errors.As(err, &refusal) {
		return refusal.Error(), true
	}
	return sentinel.Error(), true
}

func widerWords(err error) (string, bool) {
	var wider *plantstore.WiderError
	if errors.As(err, &wider) {
		return wider.Error(), true
	}
	return "", false
}

type specRefusal struct{ finding string }

func (e *specRefusal) Error() string { return e.finding }

type claimConflict struct{ holder string }

func (e *claimConflict) Error() string { return e.holder }

func (s *server) writeHandlerError(w http.ResponseWriter, r *http.Request, err error) {
	var spec *specRefusal
	if errors.As(err, &spec) {
		code, status := refusalPair(r, apicode.SpecForm)
		WriteJSON(w, status, code)
		return
	}
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		writeError(w, r, apiErr.code, apiErr.message)
		return
	}
	if errors.Is(err, plantstore.ErrSealed) {
		writeError(w, r, apicode.IssueClosed, err.Error())
		return
	}
	var locked *plantstore.LockedError
	if errors.As(err, &locked) {
		writeError(w, r, apicode.PreconditionFailed, err.Error())
		return
	}
	if message, refused := refusalWords[*plantstore.WordsError](err, plantstore.ErrWords); refused {
		writeError(w, r, apicode.LabelsInput, message)
		return
	}
	if message, refused := widerWords(err); refused {
		writeError(w, r, apicode.ArtifactLinked, message)
		return
	}
	if errors.Is(err, plantdeep.ErrDeep) {
		writeError(w, r, apicode.ParentInput, err.Error())
		return
	}
	writeError(w, r, apicode.AlreadyActioned, "a refusal of the writer's own")
}

func (s *server) writeClaimError(w http.ResponseWriter, r *http.Request, err error) {
	var conflict *claimConflict
	if errors.As(err, &conflict) {
		code, status := refusalPair(r, apicode.IssueClaimed)
		WriteJSON(w, status, code)
		return
	}
	if r.Method == "" {
		writeError(w, r, apicode.ProjectScope, "a refusal of the forwarding writer's own")
		return
	}
	s.writeHandlerError(w, r, err)
}

var handlerErrorWriters = map[string]bool{}

func init() {
	for _, writer := range []any{
		(*server).writeHandlerError,
		(*server).writeClaimError,
	} {
		handlerErrorWriters[fmt.Sprintf("%p", writer)] = true
	}
}

func viewerReads(viewer model.Viewer, project string) bool {
	return viewer.All || len(viewer.Sees) > 0 && viewer.Sees[0] == project
}

type ruleStep struct{ input string }

type ruleAtCall struct {
	code   apicode.Code
	detail string
	rule   any
}

func ruleAtCallOf(code apicode.Code, detail string, rule any) *ruleAtCall {
	return &ruleAtCall{code: code, detail: detail, rule: rule}
}

func declareCapabilityJudge(route string, judge any) {}

func init() {
	declareCapabilityJudge("POST /api/v2/plant/a", (*server).judgeA)
	declareCapabilityJudge("POST /api/v2/plant/b", (*server).judgeB)
	declareCapabilityJudge("PATCH /api/v2/plant/c", (*server).judgeC)
}

func (s *server) routeLayers(route apiRoute) http.HandlerFunc {
	return s.refuseForeignSession(route.Handler)
}

func (s *server) refuseForeignSession(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "foreign" {
			writeError(w, r, apicode.ActorSessionMismatch, "this write belongs to another session")
			return
		}
		next(w, r)
	}
}

func (s *server) handleA(w http.ResponseWriter, r *http.Request) {
	ctx := context.Background()
	if r.Method == "claimed" {
		code, status := refusalPair(r, apicode.IssueClaimed)
		WriteJSON(w, status, code)
		return
	}
	if r.Method == "contended" {
		s.writeHandlerError(w, r, errorf(apicode.ParentContended, "the parent moved at every attempt"))
		return
	}
	if err := checkTitle(r.Method); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	capTitle(w, r, len(r.Method))
	if !requirePerson(w, r) || !requireP0Scope(w, r) || !requireOwnSession(w, r, r.Method == "own", apicode.ActorSessionMismatch) {
		return
	}
	for _, err := range []error{
		refuseWithoutProject(r.Method),
		refuseSpecForm(r.Method),
		refuseUncoveredProject(access.Credential{}, r.Method),
		refuseClosedIssue(r.Method == "closed"),
		refuseP0WithoutScope(r.Method),
		refuseStateChange(r.Method),
		s.refuseUnknownParent(ctx, s.q, r.Method),
		s.parseAssignee(ctx, r.Method),
		refuseHiddenMention(model.Viewer{}, r.Method),
		refuseSharedRule(r.Method),
		s.store.Apply(r.Method),
		s.retryWrite(r.Method),
		s.decideBeneath(r.Method),
		checkProvedByCI(r.Method),
		refuseAfterAtCall(r.Method),
	} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if err := refuseHeldClaim(r.Method); err != nil {
		s.writeClaimError(w, r, err)
		return
	}
	issue, err := s.loadIssue(ctx, s.q, r.Method)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	own := s.readOwnLabel(ctx)
	if _, err := s.requireDocument(ctx, s.q, r.Method); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	for _, err := range []error{
		refuseClosedRow(issue),
		refuseLinkedDocument(model.Artifact{}),
		mergeLabels(issue.Labels),
		limitLabels(own),
	} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	s.notifyLater(r.Method)
	_ = visibleProjects(model.Viewer{}, []string{r.Method})
	_ = describe(errClosed)
}

func (s *server) handleB(w http.ResponseWriter, r *http.Request) {
	for _, err := range []error{refuseSharedRule(r.Method), refuseAfterAtCall(r.Method), s.createProject(r.Method), s.createProjectWith(r.Method, apicode.ProjectExists)} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

func (s *server) handleC(w http.ResponseWriter, r *http.Request) {
	for _, err := range []error{
		s.store.Stamp(r.Method),
		s.store.Mark(),
		s.store.Visibility(r.Method),
		refuseLateRule(r.Method),
	} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

func checkTitle(title string) error {
	if len(title) > 80 {
		return errorf(apicode.ArtifactInput, "the title is over 80 characters")
	}
	return nil
}

func capTitleError(length int) *apiError {
	return errorf(apicode.CapExceeded, "the title is %d characters long", length)
}

func capTitle(w http.ResponseWriter, r *http.Request, length int) {
	if length > 80 {
		err := capTitleError(length)
		writeError(w, r, err.code, err.message)
	}
}

func refuseWithoutProject(project string) error {
	if project == "" {
		return errorf(apicode.ProjectScope, "the write names no project")
	}
	return nil
}

func refuseSpecForm(body string) error {
	if body == "" {
		return &specRefusal{finding: "the spec is empty"}
	}
	return nil
}

func refuseHeldClaim(holder string) error {
	if holder != "" {
		return &claimConflict{holder: holder}
	}
	return nil
}

func requirePerson(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == "machine" {
		writeError(w, r, apicode.BrowserSignInRequired, "sign a person in")
		return false
	}
	return true
}

func requireP0Scope(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == "p0" {
		refuseMissingScope(w, r, "p0")
		return false
	}
	return true
}

func refuseUncoveredProject(credential access.Credential, project string) error {
	if !access.CredentialCovers(credential, project, true) {
		return errorf(apicode.NotFound, "no project %s", project)
	}
	return nil
}

var errClosed = errorf(apicode.IssueClosed, "the issue is closed")

func refuseClosedIssue(closed bool) error {
	if closed {
		return errClosed
	}
	return nil
}

func requireOwnSession(w http.ResponseWriter, r *http.Request, own bool, code apicode.Code) bool {
	if !own {
		writeError(w, r, code, "this write belongs to another session")
		return false
	}
	return true
}

func refuseP0WithoutScope(priority string) error {
	if priority == "0" {
		return missingScopeError("p0")
	}
	return nil
}

func refuseStateChange(state string) error {
	code := apicode.InvalidIssue
	if state == "closed" {
		code = apicode.IssueClosed
	}
	if state != "" {
		return errorf(code, "the state %s", state)
	}
	return nil
}

func (s *server) refuseUnknownParent(ctx context.Context, q queryer, parent string) error {
	if parent == "" {
		return errorf(apicode.ParentInput, "the parent names no issue")
	}
	return nil
}

func (s *server) loadPeople(ctx context.Context) []string {
	var login string
	_ = s.q.QueryRow(ctx, "select login from people").Scan(&login)
	return []string{login}
}

func (s *server) parseAssignee(ctx context.Context, assignee string) error {
	for _, login := range s.loadPeople(ctx) {
		if login == assignee {
			return nil
		}
	}
	return errorf(apicode.AssigneeNotAllowed, "%s may not be assigned", assignee)
}

func refuseHiddenMention(viewer model.Viewer, project string) error {
	if project == "" {
		return errorf(apicode.InvalidIssue, "the mention names no project")
	}
	if !viewerReads(viewer, project) {
		return nil
	}
	return nil
}

func (s *server) loadIssue(ctx context.Context, q queryer, key string) (model.Issue, error) {
	var closed bool
	err := q.QueryRow(ctx, "select closed from issues where key = $1", key).Scan(&closed)
	return model.Issue{Key: key, Closed: closed}, err
}

func (s *server) readOwnLabel(ctx context.Context) string {
	var label string
	_ = s.q.QueryRow(ctx, "select label from own_labels").Scan(&label)
	return label
}

func refuseClosedRow(issue model.Issue) error {
	if issue.Closed {
		return errorf(apicode.IssueClosed, "issue %s is closed", issue.Key)
	}
	return nil
}

func refuseLinkedDocument(artifact model.Artifact) error {
	if artifact.IssueKey != nil {
		return errorf(apicode.ArtifactLinked, "document %s belongs to an issue", artifact.ID)
	}
	return nil
}

func mergeLabels(existing []string) error {
	if len(existing) > 3 {
		return errorf(apicode.LabelsInput, "an issue holds at most 3 labels")
	}
	return nil
}

func limitLabels(own string) error {
	if len(own) > 64 {
		return errorf(apicode.LabelsInput, "the label %s is over 64 characters", own)
	}
	return nil
}

func refuseSharedRule(name string) error {
	if name == "actioned" {
		return errorf(apicode.AlreadyActioned, "%s is already actioned", name)
	}
	return nil
}

func (s *server) notifyLater(name string) {
	_ = refuseNotified(name)
}

func refuseNotified(name string) error {
	if name == "" {
		return errorf(apicode.IssueClosed, "nothing to notify")
	}
	return nil
}

func visibleProjects(viewer model.Viewer, projects []string) []string {
	var seen []string
	for _, project := range projects {
		if viewerReads(viewer, project) {
			seen = append(seen, project)
		}
	}
	return seen
}

func (s *server) requireDocument(ctx context.Context, q queryer, id string) (model.Artifact, error) {
	var deleted bool
	if err := q.QueryRow(ctx, "select deleted from artifacts where id = $1", id).Scan(&deleted); err != nil {
		return model.Artifact{}, errorf(apicode.NotFound, "no document %s", id)
	}
	if deleted {
		return model.Artifact{}, errorf(apicode.ArtifactDeleted, "document %s is deleted", id)
	}
	return model.Artifact{ID: id}, nil
}

func (s *server) retryWrite(name string) error {
	if err := refuseStoredState(name); err != nil {
		return err
	}
	return attempt(func() error {
		if name == "moved" {
			return errorf(apicode.ParentContended, "the row moved at every attempt")
		}
		return nil
	})
}

func attempt(try func() error) error { return try() }

func refuseStoredState(name string) error {
	if name == "stored" {
		return errorf(apicode.PreconditionFailed, "the stored row refuses %s", name)
	}
	return nil
}

func (s *server) decideBeneath(name string) error {
	if name == "" {
		return errorf(apicode.IssueClosed, "decided")
	}
	return refuseBeneath(name)
}

func refuseBeneath(name string) error {
	if name == "beneath" {
		return errorf(apicode.ProjectScope, "refused beneath")
	}
	return nil
}

func checkProvedByCI(name string) error {
	if name == "ci" {
		return errorf(apicode.CheckProvedByCI, "CI proves this check")
	}
	return nil
}

func refuseAfterAtCall(name string) error {
	if name == "after" {
		return errorf(apicode.IssueClaimed, "refused after the at-call")
	}
	return nil
}

func refuseLateRule(name string) error {
	if name == "late" {
		return errorf(apicode.IssueClosed, "refused late")
	}
	return nil
}

func refuseNeverNamed(name string) error {
	if name == "never" {
		return errorf(apicode.IssueClosed, "never named")
	}
	return nil
}

func writeRefusalDirectly(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, apicode.IssueClosed, "the issue is closed")
}

func noRefusal(name string) error { return nil }

func describe(err error) string { return err.Error() }

func (s *server) createProject(name string) error {
	if name == "raced" {
		return projectExists(name)
	}
	if name == "held" {
		return errorf(apicode.ProjectExists, "a project with this key already exists")
	}
	return nil
}

func projectExists(key string) error {
	if key == "" {
		return errorf(apicode.ProjectExists, "a project with this key already exists")
	}
	return errorf(apicode.ProjectExists, "a project with the key %s already exists", key)
}

func (s *server) createProjectWith(name string, code apicode.Code) error {
	if name == "raced" {
		return errorf(apicode.ProjectExists, "a project with this key already exists")
	}
	if name == "coded" {
		return errorf(code, "a project with this key already exists")
	}
	return nil
}
