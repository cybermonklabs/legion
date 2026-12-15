package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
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
	// every agent host carries on each model request.
	sessionAnswersWindow = 72 * time.Hour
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
// plus one item.
//
// At a cut the window counts from the cut (decision 12 of INFRA-4620's plan): since defaults to
// the cut less 72 hours, and a since older than the cut less 7 days is refused. A since later
// than the cut answers no items, since nothing after the cut exists at it, so an agent host's own
// poll under a token that carries a cut is answered and not refused. If publication evidence is
// missing for an event that names this session, of an item the caller may read, the answer leaves
// out items and total together.
// Otherwise the answer leaves out the question of each item's ask whose wording at the cut no
// record gives (sessionAnswersAtTheCut), after max_chars has cut the list.
func (s *server) listSessionAnswers(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	session, err := requestSessionID(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	query := r.URL.Query()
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
	viewer, held, err := s.heldViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	items := []model.SessionAnswer{}
	if !since.After(now) {
		if items, err = s.heldSessionAnswers(r.Context(), viewer, held, session, since, commandOutcomes); err != nil {
			if errors.Is(err, sessionanswers.ErrPublicationAtCutUnknown) {
				leaveOut(r.Context(), "/items", "/total")
				WriteJSON(w, http.StatusOK, model.SessionAnswersResponse{SessionID: session, Since: since})
				return
			}
			s.writeHandlerError(w, r, err)
			return
		}
	}
	response := model.SessionAnswersResponse{SessionID: session, Since: since, Total: len(items), Items: items}
	if limited {
		response.Items = sessionAnswersWithin(items, maxChars)
	}
	if err := s.sessionAnswersAtTheCut(r.Context(), response.Items); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, response)
}

// heldSessionAnswers is session's answers since since as viewer may read them, the whole window,
// which both versions of the answers read hold before they count, page or cut it at max_chars.
// A viewer that sees every row (held false) reads sessionanswers.List. Any other reads nothing of
// a session it may not see (sessionAnswersSessionSeen), not even its list, whose publication
// evidence at a cut could tell that session from one nobody holds; of a session it sees, it reads
// sessionanswers.ListHeld less each item it may not read (sessionAnswersReadable).
func (s *server) heldSessionAnswers(ctx context.Context, viewer model.Viewer, held bool, session string, since time.Time, commandOutcomes bool) ([]model.SessionAnswer, error) {
	pool := s.deps.Store.Pool
	if !held {
		return sessionanswers.List(ctx, pool, session, since, commandOutcomes)
	}
	var seen bool
	if err := pool.QueryRow(asof.WithoutCut(ctx), sessionAnswersSessionSeen, session, access.VisibilityArgument(viewer)).Scan(&seen); err != nil {
		return nil, fmt.Errorf("read whether the caller sees session %q: %w", session, err)
	}
	if !seen {
		return []model.SessionAnswer{}, nil
	}
	items, err := sessionanswers.ListHeld(ctx, pool, session, since, commandOutcomes, viewer)
	if err != nil {
		return nil, err
	}
	return sessionAnswersReadable(ctx, pool, viewer, items)
}

// sessionAnswersSessionSeen answers whether the viewer bound at $2 may see the session $1
// (access.SessionClause), as it stands now whatever cut the read is at.
var sessionAnswersSessionSeen = `select ` + access.SessionClause("$1::text", "$2")

// sessionAnswersReadable is items less each one viewer may not read, as it stands now whatever cut
// ctx reads at (sessionAnswersUnreadable).
func sessionAnswersReadable(ctx context.Context, q queryer, viewer model.Viewer, items []model.SessionAnswer) ([]model.SessionAnswer, error) {
	if len(items) == 0 {
		return items, nil
	}
	var asks, comments, messages []string
	for _, item := range items {
		switch item.Kind {
		case model.SessionAnswerKindAnswer, model.SessionAnswerKindDeclined:
			asks = append(asks, item.ID)
		case model.SessionAnswerKindComment:
			comments = append(comments, item.ID)
		case model.SessionAnswerKindMessage:
			messages = append(messages, item.ID)
		}
	}
	rows, err := q.Query(asof.WithoutCut(ctx), sessionAnswersUnreadable, asks, comments, messages, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read which answers the caller may not read: %w", err)
	}
	defer rows.Close()
	unreadable := map[[2]string]bool{}
	for rows.Next() {
		var row [2]string
		if err := rows.Scan(&row[0], &row[1]); err != nil {
			return nil, fmt.Errorf("read which answers the caller may not read: %w", err)
		}
		unreadable[row] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read which answers the caller may not read: %w", err)
	}
	return slices.DeleteFunc(items, func(item model.SessionAnswer) bool {
		row := "ask"
		switch item.Kind {
		case model.SessionAnswerKindComment:
			row = "comment"
		case model.SessionAnswerKindMessage:
			row = "message"
		}
		return unreadable[[2]string{row, item.ID}]
	}), nil
}

// sessionAnswersUnreadable is each row among the asks $1, the comments $2 and the messages $3,
// each by its id as text as sessionanswers.List reads it, that the viewer bound at $4 may not
// read: an ask, whose answer or decline an item carries, and a comment by its owner
// (access.ItemOwnerClause), and a message by its issue or its conversation (access.MessageClause).
var sessionAnswersUnreadable = `
	select 'ask', a.id::text from asks a
	where a.id::text = any($1::text[]) and not ` + access.ItemOwnerClause("a.issue_key", "a.artifact_id", "$4") + `
	union all
	select 'comment', c.id::text from comments c
	where c.id::text = any($2::text[]) and not ` + access.ItemOwnerClause("c.issue_key", "c.artifact_id", "$4") + `
	union all
	select 'message', m.id::text from messages m
	where m.id::text = any($3::text[]) and not ` + access.MessageClause("m", "$4")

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
