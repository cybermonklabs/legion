package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

const targetedCommentsText = "targeted_comments=true gives each item the session's own attempt reached, sent or queued to the session " +
	"or, with command_outcomes, a failed accepted command, as a comment marked targeted. Without it, a post that reached the session " +
	"in a message frame, as Dispatch sent posts before it stored messages as comments, comes as a message marked targeted, " +
	"and every other post as a comment with no mark. " +
	"A value other than one true or false is 400 INVALID_QUERY."

func timedAnswersReads(latency *sessionanswers.Latency, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		read := latency.Begin()
		defer read.End()
		handler(w, r)
	}
}

// refuseAnswersOfAnotherPerson holds a read of a session's answers to the person rule of a direct
// conversation's read (refuseNamedConversationSession): the answers carry the direct messages
// written to the session, which a credential without the person scope reads only as a session of
// its own person.
func (s *server) refuseAnswersOfAnotherPerson(ctx context.Context, caller model.Actor, session string) error {
	if caller.Credential.Holds(model.ScopePerson) {
		return nil
	}
	return s.refuseNamedConversationSession(ctx, caller, session)
}

func (s *server) listSessionAnswers(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	session, err := requestSessionID(r)
	if err == nil {
		err = s.refuseAnswersOfAnotherPerson(r.Context(), caller, session)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	query := r.URL.Query()
	if _, after := query["after"]; after {
		s.listSessionAnswerChanges(w, r, caller, session, query)
		return
	}
	now := s.clock().Now().UTC()
	cut, atCut := asof.CutFrom(r.Context())
	if atCut {
		now = cut.Time()
	}
	since, err := parseSessionAnswersSince(query, now, atCut)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	maxChars, limited, valid := parseQueryInt(query, "max_chars", 1, sessionAnswersMaxChars)
	if limited && !valid {
		s.writeHandlerError(w, r, errorf(apicode.InvalidQuery,
			"max_chars must be one integer from 1 to %d", sessionAnswersMaxChars))
		return
	}
	commandOutcomes, declared, valid := parseQueryBool(query, "command_outcomes", false, false)
	if declared && !valid {
		writeError(w, r, apicode.InvalidQuery, "command_outcomes must be true or false")
		return
	}
	targetedComments, declared, valid := parseQueryBool(query, "targeted_comments", false, false)
	if declared && !valid {
		writeError(w, r, apicode.InvalidQuery, "targeted_comments must be true or false")
		return
	}
	var cursor string
	if !atCut && !limited {
		horizon, err := s.sinceHorizon(r.Context(), referencesSinceWait)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		position, err := sessionanswers.PositionAt(r.Context(), s.deps.Store.Pool, horizon)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		cursor = position.Cursor()
	}
	items := []model.SessionAnswer{}
	if !since.After(now) {
		viewer, err := s.viewerAt(r.Context(), caller)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if items, err = sessionanswers.List(r.Context(), s.deps.Store.Pool, viewer, session, since, commandOutcomes, targetedComments); err != nil {
			if errors.Is(err, sessionanswers.ErrPublicationAtCutUnknown) {
				leaveOut(r.Context(), "/items", "/total")
				WriteJSON(w, http.StatusOK, displaymodel.SessionAnswersResponse{SessionID: session, Since: since})
				return
			}
			s.writeHandlerError(w, r, err)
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
	trees := wantsDisplayTrees(r)
	if err := s.sessionAnswersAtTheCut(r.Context(), response.Items, trees); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), trees)
	shapeSessionAnswers(reader, response.Items)
	reader.resolve()
	WriteJSON(w, http.StatusOK, response)
}

func shapeSessionAnswers(reader *displayTreeReader, items []displaymodel.SessionAnswerWithTrees) {
	if reader == nil {
		return
	}
	for index := range items {
		item := &items[index]
		reader.textIn(texttrees.ModeOfKind(item.Kind), &item.TextTree, item.Text)
		if item.Ask != nil {
			reader.text(&item.Ask.QuestionTree, item.Ask.Question)
		}
		registerSelectedLabels(reader, item.Selected, &item.SelectedTrees)
	}
}

func (s *server) listSessionAnswerChanges(w http.ResponseWriter, r *http.Request, caller model.Actor, session string, query url.Values) {
	values := query["after"]
	if len(values) != 1 {
		writeError(w, r, apicode.InvalidQuery, "after must be one cursor an answers read answered")
		return
	}
	for _, parameter := range []string{"since", "max_chars"} {
		if _, present := query[parameter]; present {
			writeError(w, r, apicode.InvalidQuery,
				"after reads everything that changed since the read that answered its cursor, so it takes no since and no max_chars")
			return
		}
	}
	after, err := sessionanswers.ParseCursor(values[0])
	if err != nil {
		writeError(w, r, apicode.InvalidQuery, "after must be the cursor an answers read answered")
		return
	}
	commandOutcomes, declared, valid := parseQueryBool(query, "command_outcomes", false, false)
	if declared && !valid {
		writeError(w, r, apicode.InvalidQuery, "command_outcomes must be true or false")
		return
	}
	targetedComments, declared, valid := parseQueryBool(query, "targeted_comments", false, false)
	if declared && !valid {
		writeError(w, r, apicode.InvalidQuery, "targeted_comments must be true or false")
		return
	}
	answer := displaymodel.SessionAnswersChanges{
		SessionID: session, Cursor: after.Cursor(), Changed: []displaymodel.SessionAnswerWithTrees{}, Removed: []model.SessionAnswerRef{},
	}
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		WriteJSON(w, http.StatusOK, answer)
		return
	}
	horizon, err := s.sinceHorizon(r.Context(), referencesSinceWait)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	since := s.clock().Now().UTC().Add(-sessionAnswersOldest)
	viewer, err := s.viewerAt(r.Context(), caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	change, err := sessionanswers.Changes(r.Context(), s.deps.Store.Pool, viewer, session, after, horizon, since, commandOutcomes, targetedComments)
	if errors.Is(err, sessionanswers.ErrCursorStale) {
		writeError(w, r, apicode.AnswersCursorStale,
			"the cursor is stale or too far behind: read the whole list again, with no after, for a new cursor")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer.Cursor, answer.Changed, answer.Removed = change.Next.Cursor(), displaymodel.SessionAnswersWithTrees(change.Changed), change.Removed
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	shapeSessionAnswers(reader, answer.Changed)
	reader.resolve()
	WriteJSON(w, http.StatusOK, answer)
}

func parseSessionAnswersSince(query url.Values, now time.Time, atCut bool) (time.Time, error) {
	values, present := query["since"]
	if !present {
		return now.Add(-sessionAnswersWindow), nil
	}
	if len(values) != 1 {
		return time.Time{}, errorf(apicode.InvalidQuery, "since must be one RFC3339 timestamp")
	}
	since, err := time.Parse(time.RFC3339, values[0])
	if err != nil {
		return time.Time{}, errorf(apicode.InvalidQuery, "since must be an RFC3339 timestamp")
	}
	if atCut {
		since = since.UTC()
		if since.Before(now.Add(-sessionAnswersOldest)) {
			return time.Time{}, errorf(apicode.InvalidQuery, "since must be no more than 7 days before the cut")
		}
		return since, nil
	}
	return sessionAnswersStart("since", since, now)
}

func sessionAnswersStart(name string, start, now time.Time) (time.Time, error) {
	start = start.UTC()
	if start.Before(now.Add(-sessionAnswersOldest)) {
		return time.Time{}, errorf(apicode.InvalidQuery, "%s must be no more than 7 days ago", name)
	}
	if start.After(now) {
		return time.Time{}, errorf(apicode.InvalidQuery, "%s must not be in the future", name)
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
