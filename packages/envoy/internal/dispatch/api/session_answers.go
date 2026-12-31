package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const (
	sessionAnswersWindow   = sessionanswers.Window
	sessionAnswersOldest   = 7 * 24 * time.Hour
	sessionAnswersMaxChars = 100_000
)

const sessionAnswersReadAccess = "Items from a project are included only if the caller may read that project. " +
	"Answers and declines on asks with no project, comments on conversation files, and messages with no issue do not use conversation access checks. " +
	"The answers carry the session's direct messages, so a credential without the person scope that names a person, a personal token, is refused " +
	"a session that a secrets-broker token proved last for another person (403 ACTOR_SESSION_MISMATCH); the deployment's shared token and a " +
	"service-account token name no person and are not judged so."

const sessionAnswersCursorRecovery = "the cursor is stale or too far behind: read the whole list again, with no after, for a new cursor"

// refuseAnswersOfAnotherPerson holds a read of a session's answers to the person rule of a direct
// conversation's read (RefuseNamedConversationSession): the answers carry the direct messages
// written to the session, which a credential without the person scope reads only as a session of
// its own person.
func (s *server) refuseAnswersOfAnotherPerson(ctx context.Context, caller model.Actor, session string) error {
	if caller.Credential.Holds(model.ScopePerson) {
		return nil
	}
	return s.RefuseNamedConversationSession(ctx, s.Database(), caller, session)
}

// answersCursorViewer reads caller's projects afresh for an answers read that takes or answers a
// cursor, and answers r carrying them. It is called after the read's horizon: the request's own read
// of them came first, at its admission, and a project that the caller gained between the two would be
// neither in the list at the horizon nor in an event that a later after read walks.
func (s *server) answersCursorViewer(r *http.Request, caller model.Actor) (*http.Request, model.Viewer, error) {
	ctx, viewer, err := core.SnapshotViewerOf(core.WithRequestViewer(r.Context(), caller), s.Deps.Store.Pool)
	if err != nil {
		return r, model.Viewer{}, err
	}
	return r.WithContext(ctx), viewer, nil
}

func (s *server) listSessionAnswers(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	session, err := core.RequestSessionID(r)
	if err == nil {
		err = s.refuseAnswersOfAnotherPerson(r.Context(), caller, session)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	query := r.URL.Query()
	if _, after := query["after"]; after {
		s.listSessionAnswerChanges(w, r, caller, session, query)
		return
	}
	now := s.Clock().Now().UTC()
	cut, atCut := asof.CutFrom(r.Context())
	if atCut {
		now = cut.Time()
	}
	since, err := parseSessionAnswersSince(query, now, atCut)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	maxChars, limited, valid := apiform.QueryInt(query, "max_chars", 1, sessionAnswersMaxChars)
	if limited && !valid {
		s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidQuery,
			"max_chars must be one integer from 1 to %d", sessionAnswersMaxChars))
		return
	}
	commandOutcomes, declared, valid := apiform.QueryBool(query, "command_outcomes", false, false)
	if declared && !valid {
		core.WriteError(w, r, apicode.InvalidQuery, "command_outcomes must be true or false")
		return
	}
	needsCursor, listed := !atCut && !limited, !since.After(now)
	var cursor string
	items := []model.SessionAnswer{}
	var horizon int64
	var proven bool
	if needsCursor {
		if horizon, proven, err = s.SinceHorizon(r.Context(), core.ReferencesSinceWait); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	var viewer model.Viewer
	switch {
	case needsCursor:
		r, viewer, err = s.answersCursorViewer(r, caller)
	case listed:
		viewer, err = s.ViewerAt(r.Context(), caller)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	switch {
	case proven:
		position, read, err := sessionanswers.ListAsOf(r.Context(), s.Deps.Store.Pool, viewer, session, horizon, since, now.Add(-sessionAnswersOldest), commandOutcomes)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		cursor = position.Cursor()
		if listed {
			items = read
		}
	case listed:
		if items, err = sessionanswers.List(r.Context(), s.Deps.Store.Pool, viewer, session, since, commandOutcomes); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	within := items
	if limited {
		within = sessionAnswersWithin(items, maxChars)
	}
	response := displaymodel.SessionAnswersResponse{
		SessionID: session, Since: since, Total: len(items), Items: displaymodel.SessionAnswersWithTrees(within), Cursor: cursor,
	}
	trees := texttrees.Wanted(r)
	if err := s.sessionAnswersAtTheCut(r.Context(), response.Items, trees); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), trees)
	shapeSessionAnswers(reader, response.Items)
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, response)
}

func shapeSessionAnswers(reader *texttrees.Reader, items []displaymodel.SessionAnswerWithTrees) {
	if reader == nil {
		return
	}
	for index := range items {
		item := &items[index]
		reader.TextIn(texttrees.ModeOfKind(item.Kind), &item.TextTree, item.Text)
		if item.Ask != nil {
			reader.Text(&item.Ask.QuestionTree, item.Ask.Question)
		}
		texttrees.RegisterSelectedLabels(reader, item.Selected, &item.SelectedTrees)
	}
}

func (s *server) listSessionAnswerChanges(w http.ResponseWriter, r *http.Request, caller model.Actor, session string, query url.Values) {
	values := query["after"]
	if len(values) != 1 {
		core.WriteError(w, r, apicode.InvalidQuery, "after must be one cursor an answers read answered")
		return
	}
	for _, parameter := range []string{"since", "max_chars"} {
		if _, present := query[parameter]; present {
			core.WriteError(w, r, apicode.InvalidQuery,
				"after reads everything that changed since the read that answered its cursor, so it takes no since and no max_chars")
			return
		}
	}
	after, err := sessionanswers.ParseCursor(values[0])
	if errors.Is(err, sessionanswers.ErrCursorStale) {
		core.WriteError(w, r, apicode.AnswersCursorStale, sessionAnswersCursorRecovery)
		return
	}
	if err != nil {
		core.WriteError(w, r, apicode.InvalidQuery, "after must be the cursor an answers read answered")
		return
	}
	commandOutcomes, declared, valid := apiform.QueryBool(query, "command_outcomes", false, false)
	if declared && !valid {
		core.WriteError(w, r, apicode.InvalidQuery, "command_outcomes must be true or false")
		return
	}
	answer := displaymodel.SessionAnswersChanges{
		SessionID: session, Cursor: after.Cursor(), Changed: []displaymodel.SessionAnswerWithTrees{}, Removed: []model.SessionAnswerRef{},
	}
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		core.WriteJSON(w, http.StatusOK, answer)
		return
	}
	horizon, _, err := s.SinceHorizon(r.Context(), core.ReferencesSinceWait)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	since := s.Clock().Now().UTC().Add(-sessionAnswersOldest)
	r, viewer, err := s.answersCursorViewer(r, caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	change, err := sessionanswers.Changes(r.Context(), s.Deps.Store.Pool, viewer, session, after, horizon, since, commandOutcomes)
	if errors.Is(err, sessionanswers.ErrCursorStale) {
		core.WriteError(w, r, apicode.AnswersCursorStale, sessionAnswersCursorRecovery)
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer.Cursor, answer.Changed, answer.Removed = change.Next.Cursor(), displaymodel.SessionAnswersWithTrees(change.Changed), change.Removed
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	shapeSessionAnswers(reader, answer.Changed)
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, answer)
}

func parseSessionAnswersSince(query url.Values, now time.Time, atCut bool) (time.Time, error) {
	values, present := query["since"]
	if !present {
		return now.Add(-sessionAnswersWindow), nil
	}
	if len(values) != 1 {
		return time.Time{}, core.Errorf(apicode.InvalidQuery, "since must be one RFC3339 timestamp")
	}
	since, err := time.Parse(time.RFC3339, values[0])
	if err != nil {
		return time.Time{}, core.Errorf(apicode.InvalidQuery, "since must be an RFC3339 timestamp")
	}
	if atCut {
		since = since.UTC()
		if since.Before(now.Add(-sessionAnswersOldest)) {
			return time.Time{}, core.Errorf(apicode.InvalidQuery, "since must be no more than 7 days before the cut")
		}
		return since, nil
	}
	return sessionAnswersStart("since", since, now)
}

func sessionAnswersStart(name string, start, now time.Time) (time.Time, error) {
	start = start.UTC()
	if start.Before(now.Add(-sessionAnswersOldest)) {
		return time.Time{}, core.Errorf(apicode.InvalidQuery, "%s must be no more than 7 days ago", name)
	}
	if start.After(now) {
		return time.Time{}, core.Errorf(apicode.InvalidQuery, "%s must not be in the future", name)
	}
	return start, nil
}

func sessionAnswersWithin(items []model.SessionAnswer, maxChars int) []model.SessionAnswer {
	sum := 0
	for index, item := range items {
		sum += text.Units16(item.Text) + text.Units16(item.DispatchWords)
		if sum > maxChars {
			return items[:index+1]
		}
	}
	return items
}
