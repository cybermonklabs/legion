package usecases

import (
	"cmp"
	"context"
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
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/results"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// keptAnswers is what the kept success of each row's write names, for the rows that do not state it in their policy's
// KeptAnswer. An operation of a module states its own.
var keptAnswers = map[string]routing.KeptAnswer{
	"POST /issues":         routing.KeptIssue,
	"POST /projects":       routing.KeptProject,
	"POST /going-requests": routing.KeptQuestion,
	"POST /going-runs":     routing.KeptRun,

	"POST /issues/{key}/results":                routing.KeptCheck,
	"POST /issues/{key}/results/dry-run":        routing.KeptDryRun,
	"POST /issues/{key}/result-carries":         routing.KeptCheck,
	"POST /issues/{key}/result-carries/dry-run": routing.KeptDryRun,
	"POST /issues/{key}/check-in/reminders":     routing.KeptReminder,

	"POST /agents/{session_id}/interrupts":     routing.KeptAgent,
	"POST /agents/{session_id}/messages":       routing.KeptNoProject,
	"POST /broadcasts":                         routing.KeptBroadcast,
	"DELETE /credential-grants/{id}":           routing.KeptNoProject,
	"POST /credential-grants/{id}/revoke":      routing.KeptNoProject,
	"POST /credential-requests/machine-lookup": routing.KeptNoProject,
	"POST /credential-requests/{id}/approve":   routing.KeptNoProject,
	"POST /credential-requests/{id}/deny":      routing.KeptNoProject,
	"POST /credential-requests/{id}/dismiss":   routing.KeptNoProject,
	"PUT /credential-requests/{id}/state":      routing.KeptNoProject,
	"POST /definitions":                        routing.KeptNoProject,
	"POST /deploys":                            routing.KeptNoProject,
	"POST /machine-login-lookups":              routing.KeptNoProject,
	"POST /me/inbox/dismiss":                   routing.KeptNoProject,
	"POST /me/inbox/dismiss-by-type":           routing.KeptNoProject,
	"POST /me/inbox/read":                      routing.KeptNoProject,
	"POST /me/inbox/read-by-type":              routing.KeptNoProject,
	"PATCH /me/marks":                          routing.KeptMarks,
	"PATCH /me/marks/{kind}/{id}":              routing.KeptMarks,
	"PUT /members/{email}":                     routing.KeptNoProject,
	"POST /priorities":                         routing.KeptNoProject,
	"PATCH /priorities/{id}":                   routing.KeptNoProject,
	"DELETE /priorities/{id}":                  routing.KeptNoProject,
	"POST /search-records/{id}/opened-hits":    routing.KeptNoProject,
	"PUT /settings/delivery":                   routing.KeptNoProject,
	"DELETE /settings/new-issue":               routing.KeptNoProject,
	"PUT /settings/new-issue":                  routing.KeptNoProject,
}

func KeptAnswerOf(route core.ApiRoute) routing.KeptAnswer {
	if route.KeptAnswer != routing.KeptUnstated {
		return route.KeptAnswer
	}
	row := route.RowAddress()
	names := keptAnswers[row.Method+" "+row.Pattern]
	if names == routing.KeptUnstated && apiaccess.SightHoldsNoRow(route.Sight) {
		return routing.KeptNoProject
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
	if names == routing.KeptMarks && !(&apiinbox.Server{Server: s.Server}).SeesMarked(&core.ReplayedRefusal{ResponseWriter: w, Hidden: true}, r) {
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
	ofResult := names == routing.KeptCheck || names == routing.KeptDryRun
	notThere := (missing != nil || ofResult) && held.Status != nil && *held.Status == http.StatusNotFound
	var err error
	switch {
	case notThere && names != routing.KeptReminder, route.JudgesStoredSuccess(held):
	case ofResult && (refused || names == routing.KeptDryRun):
		err = s.refuseUnplacedCheck(r)
	case requestkit.SightReadsPathRow(mounted.Sight) && (names == routing.KeptUnstated || refused && names != routing.KeptReminder):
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
	case held.Succeeded() && !held.Committed && names != routing.KeptDryRun:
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
func (s *Server) refuseKept(w http.ResponseWriter, r *http.Request, names routing.KeptAnswer, held core.HeldRequestKey) error {
	if names == routing.KeptReminder {
		caller, _, admitted := core.AdmittedCallerOf(r)
		// A shared token has no writer mark. Its matching request body names the same actor.
		if !admitted || access.WriterMark(caller) != held.Writer {
			return ErrKeptForAnother
		}
		return nil
	}
	refused := held.Status != nil && !held.Succeeded()
	if refused && names == routing.KeptBroadcast {
		return s.refuseTitles(r)
	}
	if names == routing.KeptNoProject || names == routing.KeptBroadcast || names == routing.KeptMarks || names == routing.KeptRun || names == routing.KeptAgent || refused {
		if err := s.RefuseOtherWriter(r, held); err != nil || refused {
			return err
		}
		switch {
		case names == routing.KeptRun && held.StoredSuccess() != nil:
			return (&apigoing.Server{Server: s.Server}).RequireStartedRun(r, held.Response)
		case names == routing.KeptAgent:
			return s.refuseUnseenAgent(w, r)
		}
		return nil
	}
	ctx := r.Context()
	if !core.ViewerHidesRows(ctx) {
		return nil
	}
	if names == routing.KeptUnstated {
		return errKeptUnjudged
	}
	stored := held.StoredSuccess()
	if stored == nil {
		return nil
	}
	if names == routing.KeptUnderParent {
		return s.refuseKeptParent(ctx, stored)
	}
	if names == routing.KeptCheck {
		seen, err := results.Of(s.Server).SeesTheCheckOf(ctx, stored)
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
	case routing.KeptIssue:
		if named.Key == "" {
			return errKeptUnjudged
		}
		return s.refuseKeptIssue(ctx, named.Key)
	case routing.KeptQuestion:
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

func (s *Server) refuseKeptIssue(ctx context.Context, key string) error {
	seen, err := core.SeenIssueKeys(ctx, s.Deps.Store.Pool, []string{key})
	if err == nil && len(seen) == 0 {
		err = pgx.ErrNoRows
	}
	return err
}

// RefuseRecovered refuses the answer that an operation's Recovery made for a repeat of a lost one, where names is
// KeptUnderParent and the caller does not see what that answer stands under.
func (s *Server) RefuseRecovered(ctx context.Context, names routing.KeptAnswer, answer any) error {
	if names != routing.KeptUnderParent || !core.ViewerHidesRows(ctx) {
		return nil
	}
	recovered, err := json.Marshal(answer)
	if err != nil {
		return fmt.Errorf("encode a recovered answer: %w", err)
	}
	if err := s.refuseKeptParent(ctx, recovered); !errors.Is(err, errKeptUnjudged) {
		return err
	}
	return core.Errorf(apicode.KeyCommitted, "Dispatch ran this request, but its answer is not given again, since %s: read what the request wrote to see it", errKeptUnjudged)
}

func (s *Server) refuseKeptParent(ctx context.Context, stored []byte) error {
	var parent struct {
		Issue      json.RawMessage `json:"issue"`
		IssueKey   string          `json:"issue_key"`
		ArtifactID string          `json:"artifact_id"`
	}
	if err := json.Unmarshal(stored, &parent); err != nil {
		return errKeptUnjudged
	}
	var key string
	if len(parent.Issue) > 0 && json.Unmarshal(parent.Issue, &key) != nil {
		var issue struct {
			Key string `json:"key"`
		}
		if json.Unmarshal(parent.Issue, &issue) != nil || issue.Key == "" {
			return errKeptUnjudged
		}
		key = issue.Key
	}
	if key = cmp.Or(key, parent.IssueKey); key != "" {
		return s.refuseKeptIssue(ctx, key)
	}
	if _, named := access.CanonicalID(parent.ArtifactID); !named {
		return errKeptUnjudged
	}
	viewer, _ := core.ViewerFrom(ctx)
	_, sees, err := core.ReadCallerRow(ctx, s.Deps.Store.Pool, routing.ProjectPathArtifact, core.StepPath{"id": parent.ArtifactID}, viewer)
	if err == nil && !sees {
		err = pgx.ErrNoRows
	}
	return err
}

func (s *Server) refuseUnseenAgent(w http.ResponseWriter, r *http.Request) error {
	session, problem := core.AgentStreamSessionID(r.PathValue("session_id"))
	if problem != "" {
		return errKeptUnjudged
	}
	_, seen, err := s.SeesAgent(r.Context(), w, session)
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
