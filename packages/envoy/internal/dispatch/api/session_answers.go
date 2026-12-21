package api

import (
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
)

const (
	// sessionAnswersWindow is the window an answers read reads when the request names no start:
	// GET /api/v1/agents/{session_id}/answers with no since, and GET
	// /api/v2/agents/{session_id}/answers with no from (listSessionAnswersV2). It is the 72 hours
	// every agent host carries on each model request, sessionanswers.Window.
	sessionAnswersWindow = sessionanswers.Window
	// sessionAnswersOldest bounds how far back a read's start may reach, /api/v1's since and
	// /api/v2's from alike (sessionAnswersStart), so one read never walks more than a week of the
	// events index.
	sessionAnswersOldest = 7 * 24 * time.Hour
	// sessionAnswersMaxChars is the largest max_chars an answers read takes: /api/v1's, checked
	// against it here, and /api/v2's, whose query tag writes the same bound
	// (sessionAnswersV2Query.MaxChars).
	sessionAnswersMaxChars = 100_000
)

// sessionAnswersRoute and sessionAnswersV2Route are the answers reads of the two versions, whose
// reads routeHandler times for the keyword fill's pause (Deps.AnswersLatency): both read
// sessionanswers.List, so a slow read of either is a slow read the fill pauses on.
const (
	sessionAnswersRoute   = http.MethodGet + " /api/v1/agents/{session_id}/answers"
	sessionAnswersV2Route = http.MethodGet + " /api/v2/agents/{session_id}/answers"
)

const sessionAnswersReadAccess = "Items from a project are included only if the caller may read that project. " +
	"Standalone comments on an agent conversation's file follow the access rule for that conversation. " +
	"Answers, declines and replies on asks with no project, and messages with no issue, do not use conversation access checks."

// timedAnswersReads serves handler, recording each request into latency from the moment the
// handler starts to the moment it returns (sessionanswers.Latency.Begin), a panic included, as
// the access-log line around it times the request.
func timedAnswersReads(latency *sessionanswers.Latency, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		read := latency.Begin()
		defer read.End()
		handler(w, r)
	}
}

// listSessionAnswers answers GET /api/v1/agents/{session_id}/answers: what people wrote that
// Dispatch delivered to one session since the window's start (sessionanswers.List), newest
// first, with total counting every item in the window. With max_chars the list stops after the
// item whose words take the running sum past max_chars, in UTF-16 units as an agent host counts
// its cap: a superset of what fits under the host's cap, and a body bounded at about that cap
// plus one item. A read of the present that names no max_chars, whose list is the window whole,
// carries a cursor: the position at the event log's horizon (sinceHorizon,
// sessionanswers.PositionAt), taken before the list is read, from which ?after= answers what
// changed (listSessionAnswerChanges). A read with max_chars carries none: changes merged into a
// list it cut would leave out what the cut left out, so it neither waits for the horizon nor reads
// a position.
//
// At a cut the window counts from the cut (decision 12 of INFRA-4620's plan): since defaults to
// the cut less 72 hours, and a since older than the cut less 7 days is refused. A since later
// than the cut answers no items, since nothing after the cut exists at it, so an agent host's own
// poll under a token that carries a cut is answered and not refused. If publication evidence is
// missing for a readable item that reached this session, the answer leaves out items and total.
// Otherwise the answer leaves out the question of each item's ask whose wording at the cut no
// record gives (sessionAnswersAtTheCut), after max_chars has cut the list. A read at a cut carries
// no cursor.
func (s *server) listSessionAnswers(w http.ResponseWriter, r *http.Request) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	session, err := requestSessionID(r)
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
	var cursor string
	if !atCut && !limited {
		horizon, err := s.sinceHorizon(r.Context())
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
		viewer, err := s.viewerOf(r.Context(), caller)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if items, err = sessionanswers.List(r.Context(), s.deps.Store.Pool, viewer, session, since, commandOutcomes); err != nil {
			if errors.Is(err, sessionanswers.ErrPublicationAtCutUnknown) {
				leaveOut(r.Context(), "/items", "/total")
				WriteJSON(w, http.StatusOK, model.SessionAnswersResponse{SessionID: session, Since: since})
				return
			}
			s.writeHandlerError(w, r, err)
			return
		}
	}
	response := model.SessionAnswersResponse{SessionID: session, Since: since, Total: len(items), Items: items, Cursor: cursor}
	if limited {
		response.Items = sessionAnswersWithin(items, maxChars)
	}
	if err := s.sessionAnswersAtTheCut(r.Context(), response.Items); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, response)
}

// listSessionAnswerChanges answers GET /api/v1/agents/{session_id}/answers?after=<cursor>: what
// changed in the session's answers since the read that answered the cursor
// (sessionanswers.Changes), up to the event log's horizon (sinceHorizon), each item rendered over
// the oldest window a read takes (sessionAnswersOldest), and the cursor the next read names. It
// reads the whole of what changed, so it takes no since and no max_chars; command_outcomes reads as
// the full read reads it. A cursor the log no longer holds, or one too far behind the horizon,
// answers 409 ANSWERS_CURSOR_STALE, and the caller reads the whole list again. At a cut nothing
// changes after any point, so the read answers no change and the cursor it was given.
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
	answer := model.SessionAnswersChanges{
		SessionID: session, Cursor: after.Cursor(), Changed: []model.SessionAnswer{}, Removed: []model.SessionAnswerRef{},
	}
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		WriteJSON(w, http.StatusOK, answer)
		return
	}
	horizon, err := s.sinceHorizon(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	since := s.clock().Now().UTC().Add(-sessionAnswersOldest)
	viewer, err := s.viewerOf(r.Context(), caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	change, err := sessionanswers.Changes(r.Context(), s.deps.Store.Pool, viewer, session, after, horizon, since, commandOutcomes)
	if errors.Is(err, sessionanswers.ErrCursorStale) {
		writeError(w, r, apicode.AnswersCursorStale,
			"the cursor is stale or too far behind: read the whole list again, with no after, for a new cursor")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer.Cursor, answer.Changed, answer.Removed = change.Next.Cursor(), change.Changed, change.Removed
	WriteJSON(w, http.StatusOK, answer)
}

// parseSessionAnswersSince reads the window's start: the request's one since, an RFC 3339 time no
// older than sessionAnswersOldest before now and not after now, or sessionAnswersWindow before
// now. At a cut now is the cut, and a since after it is the caller's to send (atCut).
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
		// At a cut the window counts back from the cut, and a since after the cut answers no items
		// rather than being refused (listSessionAnswers).
		since = since.UTC()
		if since.Before(now.Add(-sessionAnswersOldest)) {
			return time.Time{}, errorf(apicode.InvalidQuery, "since must be no more than 7 days before the cut")
		}
		return since, nil
	}
	return sessionAnswersStart("since", since, now)
}

// sessionAnswersStart holds a window's start to the bounds both versions of the route read at the
// present: no older than sessionAnswersOldest and not after now. name is the parameter that named
// it, since /api/v1 and /api/v2 call it since and from. /api/v2's route holds no history, so only
// /api/v1's reads a start at a cut, which parseSessionAnswersSince bounds itself.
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

// sessionAnswersWithin is items up to and including the one whose words take the running sum
// past maxChars, or every item when the sum never passes it. An item's words are every word it
// serves the agent: the person's own text and, on a decline, the sentences Dispatch wrote beside
// it, which are about 200 units and the whole of a decline the person wrote no note with, so a
// window of declines would otherwise answer far past what the caller asked for.
func sessionAnswersWithin(items []model.SessionAnswer, maxChars int) []model.SessionAnswer {
	sum := 0
	for index, item := range items {
		sum += itemblocks.Units16(item.Text) + itemblocks.Units16(item.DispatchWords)
		if sum > maxChars {
			return items[:index+1]
		}
	}
	return items
}
