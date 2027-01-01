package usecases

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

type keptAnswer int

const (
	KeptUnstated keptAnswer = iota
	KeptIssue
	KeptProject
	KeptQuestion
	keptNoProject
	keptBroadcast
	keptMarks
	KeptCheck
	keptDryRun
	KeptRun
	keptAgent
	keptReminder
)

// keptAnswers says what the kept success of a write names, for each keyed write whose path names no row of a project
// and whose sight class lets it answer one. KeptQuestion names the project that a question was asked of, or none.
// keptNoProject is a write whose answer holds the caller's own things, what the request sent, or rows that every full
// member reads. keptReminder holds a receipt or refusal for its writer even when the issue is public.
// keptBroadcast is one of these whose refusal names sessions by their titles. keptMarks is one whose request
// names targets that its caller can lose sight of, so each kept answer, a refusal too, goes only to a caller who still
// sees them. keptRun is the caller's own command run, which can be about a project that they no longer see. The path of a
// result names the issue alone, and its check can stand on the issue's parent, in another project: keptCheck names that
// issue, and keptDryRun is the dry run, which doesn't say where its check stands. keptAgent holds what the agent of the
// path said. A CI run's test report (POST /results) answers its own report and what the report sent, and a CI run's
// results token holds keys of its own, so its kept answer goes back to that run alone.
var keptAnswers = map[string]keptAnswer{
	"POST /issues":         KeptIssue,
	"POST /projects":       KeptProject,
	"POST /going-requests": KeptQuestion,
	"POST /going-runs":     KeptRun,

	"POST /issues/{key}/results":                KeptCheck,
	"POST /issues/{key}/results/dry-run":        keptDryRun,
	"POST /issues/{key}/result-carries":         KeptCheck,
	"POST /issues/{key}/result-carries/dry-run": keptDryRun,
	"POST /issues/{key}/check-in/reminders":     keptReminder,

	"POST /agents/{session_id}/interrupts":     keptAgent,
	"POST /agents/{session_id}/messages":       keptNoProject,
	"POST /broadcasts":                         keptBroadcast,
	"DELETE /credential-grants/{id}":           keptNoProject,
	"POST /credential-grants/{id}/revoke":      keptNoProject,
	"POST /credential-requests/machine-lookup": keptNoProject,
	"POST /credential-requests/{id}/approve":   keptNoProject,
	"POST /credential-requests/{id}/deny":      keptNoProject,
	"POST /credential-requests/{id}/dismiss":   keptNoProject,
	"PUT /credential-requests/{id}/state":      keptNoProject,
	"POST /definitions":                        keptNoProject,
	"POST /deploys":                            keptNoProject,
	"POST /machine-login-lookups":              keptNoProject,
	"POST /me/inbox/dismiss":                   keptNoProject,
	"POST /me/inbox/dismiss-by-type":           keptNoProject,
	"POST /me/inbox/read":                      keptNoProject,
	"POST /me/inbox/read-by-type":              keptNoProject,
	"PATCH /me/marks":                          keptMarks,
	"PATCH /me/marks/{kind}/{id}":              keptMarks,
	"PUT /members/{email}":                     keptNoProject,
	"POST /priorities":                         keptNoProject,
	"PATCH /priorities/{id}":                   keptNoProject,
	"DELETE /priorities/{id}":                  keptNoProject,
	"POST /search-records/{id}/opened-hits":    keptNoProject,
	"PUT /settings/delivery":                   keptNoProject,
	"DELETE /settings/new-issue":               keptNoProject,
	"PUT /settings/new-issue":                  keptNoProject,
	"POST /results":                            keptNoProject,
}

func KeptAnswerOf(route core.ApiRoute) keptAnswer {
	row := route.RowAddress()
	names := keptAnswers[row.Method+" "+row.Pattern]
	if names == KeptUnstated && apiaccess.SightHoldsNoRow(route.Sight) {
		return keptNoProject
	}
	return names
}

var (
	errKeptUnjudged   = errors.New("you may no longer see what it names")
	ErrKeptForAnother = errors.New("this agent did not write it, and it names no project to judge it by")
)

// The sight gate in front has refused a caller who doesn't see the row of the path, with two exceptions. Whoever removed
// the document that the path names passes it (ownRemovalFirst). And some routes' gate only marks the row as hidden and
// leaves the refusal to the handler: on those the handler answers the repeat too, in its own words for a missing row. An
// answer to somebody who didn't see the row either goes back as it is, since the kept answer for a row that doesn't exist
// does too, and any difference would tell the two apart. So does a kept 404 of a route whose target that gate judges, and
// of a result: it says only that the row of the path isn't there.
func (s *Server) seesKept(w http.ResponseWriter, r *http.Request, mounted core.ApiRoute, route core.KeyedRoute, held core.HeldRequestKey) bool {
	names, refused := KeptAnswerOf(mounted), held.Status != nil && !held.Succeeded()
	if names == keptMarks && !(&apiinbox.Server{Server: s.Server}).SeesMarked(&core.ReplayedRefusal{ResponseWriter: w, Hidden: true}, r) {
		return false
	}
	missing := (&apiaccess.Server{Server: s.Server}).MissingTargetAnswer(mounted)
	if missing != nil && !held.AnsweredBeforeReadCheck && hidesPathTarget(r) {
		if prepared := requestkit.PreparedKeyedRequestOf(r); prepared != nil && prepared.Handler != nil {
			missing = prepared.Handler
		}
		missing(&core.ReplayedRefusal{ResponseWriter: w, Hidden: true}, r)
		return false
	}
	ofResult := names == KeptCheck || names == keptDryRun
	notThere := (missing != nil || ofResult) && held.Status != nil && *held.Status == http.StatusNotFound
	var err error
	switch {
	case notThere && names != keptReminder, route.JudgesStoredSuccess(held):
	case ofResult && (refused || names == keptDryRun):
		err = s.refuseUnplacedCheck(r)
	case requestkit.SightReadsPathRow(mounted.Sight) && (names == KeptUnstated || refused && names != keptReminder):
	default:
		err = s.refuseKept(w, r, names, held)
	}
	switch {
	case err == nil:
		return true
	case !errors.Is(err, errKeptUnjudged) && !errors.Is(err, ErrKeptForAnother):
		if refused := (*apicode.Refused)(nil); errors.As(err, &refused) && refused.Code == apicode.GoingRunNotFound {
			w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
		}
		s.WriteHandlerError(w, r, err)
	case held.Status == nil:
		requestkit.Of(s.Server).WriteKeyCommitted(w, r, route, r.Header.Get(contracts.IdempotencyKeyHeader), held)
	case held.Succeeded() && !held.Committed && names != keptDryRun:
		s.RefuseAnswerSaying(w, r, route, held, fmt.Sprintf("Dispatch ran this request and answered %d, but that answer is not replayed, since %s: "+
			"the request stored nothing in Dispatch and may have acted elsewhere, as a stop of an agent's turn does, so check that before you send it again under a new %s",
			*held.Status, err, contracts.IdempotencyKeyHeader))
	default:
		s.RefuseAnswerNotKept(w, r, route, held, err.Error())
	}
	return false
}

func hidesPathTarget(r *http.Request) bool {
	return access.HidesID(r.Context(), r.PathValue("id")) || access.HidesIssue(r.Context(), r.PathValue("key"))
}

// A refusal can name what its caller saw then, such as a parent or an agent, so it goes back to whoever got it.
// A lost answer has no words to hold back (recoveredNamingWrites).
func (s *Server) refuseKept(w http.ResponseWriter, r *http.Request, names keptAnswer, held core.HeldRequestKey) error {
	if names == keptReminder {
		caller, _, admitted := core.AdmittedCallerOf(r)
		// A shared token has no writer mark. Its matching request body names the same actor.
		if !admitted || access.WriterMark(caller) != held.Writer {
			return ErrKeptForAnother
		}
		return nil
	}
	refused := held.Status != nil && !held.Succeeded()
	if refused && names == keptBroadcast {
		return s.refuseTitles(r)
	}
	if names == keptNoProject || names == keptBroadcast || names == keptMarks || names == KeptRun || names == keptAgent || refused {
		if err := s.RefuseOtherWriter(r, held); err != nil || refused {
			return err
		}
		switch {
		case names == KeptRun && held.StoredSuccess() != nil:
			return (&apigoing.Server{Server: s.Server}).RequireStartedRun(r, held.Response)
		case names == keptAgent:
			return s.refuseUnseenAgent(w, r)
		}
		return nil
	}
	ctx := r.Context()
	if !core.ViewerHidesRows(ctx) {
		return nil
	}
	if names == KeptUnstated {
		return errKeptUnjudged
	}
	stored := held.StoredSuccess()
	if stored == nil {
		return nil
	}
	if names == KeptCheck {
		seen, err := (&apiissues.Server{Server: s.Server}).SeesTheCheckOf(ctx, stored)
		if err == nil && !seen {
			err = errKeptUnjudged
		}
		return err
	}
	var named struct {
		Key     string `json:"key"`
		Project string `json:"project"`
	}
	if err := json.Unmarshal(stored, &named); err != nil {
		return errKeptUnjudged
	}
	project := named.Key
	switch names {
	case KeptIssue:
		if named.Key == "" {
			return errKeptUnjudged
		}
		seen, err := core.SeenIssueKeys(ctx, s.Deps.Store.Pool, []string{named.Key})
		if err == nil && len(seen) == 0 {
			err = pgx.ErrNoRows
		}
		return err
	case KeptQuestion:
		if named.Project == "" {
			return s.RefuseOtherWriter(r, held)
		}
		project = named.Project
	}
	if project == "" {
		return errKeptUnjudged
	}
	if !core.ProjectSeen(ctx)(project) {
		return core.ErrProjectNotFound()
	}
	return nil
}

func (s *Server) refuseUnseenAgent(w http.ResponseWriter, r *http.Request) error {
	session, problem := core.AgentStreamSessionID(r.PathValue("session_id"))
	if problem != "" {
		return errKeptUnjudged
	}
	seen, err := s.SeesAgent(r.Context(), w, session)
	if err == nil && !seen {
		err = errKeptUnjudged
	}
	return err
}

// The code of a refused result alone tells what kind of check its request named, and the answer of a dry run tells that
// there is one. That check can stand on a parent that the caller doesn't see, and neither says where it stands.
func (s *Server) refuseUnplacedCheck(r *http.Request) error {
	misses, err := core.CallerMissesProject(r.Context(), s.Deps.Store.Pool)
	if misses {
		return errKeptUnjudged
	}
	return err
}

// Nobody can tell from a kept refusal which of the sessions that it names by title its caller still sees. A refusal wrote
// nothing, so its caller can send the request again under a new key.
func (s *Server) refuseTitles(r *http.Request) error {
	caller, _, admitted := core.AdmittedCallerOf(r)
	if !admitted {
		return core.ErrNoAdmittedCaller
	}
	_, hides, err := s.ViewerHidingRows(r, caller)
	if hides {
		return errKeptUnjudged
	}
	return err
}

// Every agent of a person shares the person's keys, and nobody can tell from such an answer which project its words are
// about. So it goes to the person at their own sign-in, and to an agent only if the agent itself wrote it. A service, a
// CI run and a delegated session have keys of their own (requestKeyLogin). A personal token can name any session as the
// charged one, so that one counts only where the answer holds no mark.
func (s *Server) RefuseOtherWriter(r *http.Request, held core.HeldRequestKey) error {
	caller, _, admitted := core.AdmittedCallerOf(r)
	if !admitted || caller.Credential == nil || access.AtOwnSignIn(caller) || caller.Credential.Delegated || caller.Owner == nil {
		return nil
	}
	if writer := access.WriterMark(caller); writer != "" && (writer == held.Writer || held.Writer == "" && writer == "session "+held.ChargedSession) {
		return nil
	}
	_, hides, err := s.ViewerHidingRows(r, caller)
	if hides {
		return ErrKeptForAnother
	}
	return err
}
