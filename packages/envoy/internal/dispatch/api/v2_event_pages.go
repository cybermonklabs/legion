package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// This report has no outer list page: its bounds apply independently to each issue's events.
// Distinct query names keep those bounds separate from a collection's limit and offset.
type eventPagesV2Query struct {
	Issue       []string `query:"issue" required:"true"`
	IssueBefore []string `query:"issue_before"`
	EventsLimit int      `query:"events_limit" default:"200" min:"1" max:"200"`
}

type eventPagesV2 struct {
	Pages       []issueEventPageV2 `json:"pages"`
	EventsLimit int                `json:"events_limit"`
}

type issueEventPageV2 struct {
	IssueKey string                  `json:"issue_key"`
	Events   []projectedIssueEventV2 `json:"events"`
	Error    *issueEventPageErrorV2  `json:"error"`
}

// issueEventPageErrorV2 is one named issue's refusal inside a 200 answer: the code and message
// the per-issue route refuses that issue with. It is not errorBody, the body writeError answers
// for a refusal of the whole request.
type issueEventPageErrorV2 struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

// Keep the actor's existing type: the per-issue route decodes its stored JSON into model.Actor,
// preserving known fields and omitting false proven, rather than returning stored JSON verbatim.
type projectedIssueEventV2 struct {
	Seq       int         `json:"seq"`
	Type      string      `json:"type"`
	CreatedAt time.Time   `json:"created_at"`
	Actor     model.Actor `json:"actor"`
}

// eventPageCursors validates the whole batch before any issue or event read. A missing cursor
// uses the first integer beyond events.seq's range, so the same indexed range reads the newest
// page without an OR over nullable cursors.
func eventPageCursors(r *http.Request, query eventPagesV2Query) ([]int64, error) {
	if len(query.Issue) == 0 || len(query.Issue) > maxEventIDs {
		return nil, errorf(apicode.InvalidQuery, "issue names %d issues; it names from 1 to %d distinct issue keys", len(query.Issue), maxEventIDs)
	}
	indexes := make(map[string]int, len(query.Issue))
	before := make([]int64, len(query.Issue))
	for index, key := range query.Issue {
		if key == "" {
			return nil, errorf(apicode.InvalidQuery, "issue must name a nonempty issue key")
		}
		if _, repeated := indexes[key]; repeated {
			return nil, errorf(apicode.InvalidQuery, "issue repeats %q; it names from 1 to %d distinct issue keys", key, maxEventIDs)
		}
		indexes[key] = index
		before[index] = int64(maxIntegerColumn) + 1
	}
	cursors := make([]bool, len(query.Issue))
	for _, cursor := range query.IssueBefore {
		key, raw, separated := strings.Cut(cursor, ":")
		if !separated || key == "" {
			return nil, errorf(apicode.PositionInvalid, "issue_before takes <issue key>:<seq>, with seq an integer from 0 to %d; %q is none", maxIntegerColumn, cursor)
		}
		index, requested := indexes[key]
		if !requested {
			return nil, errorf(apicode.InvalidQuery, "issue_before names %q, which issue does not request", key)
		}
		if cursors[index] {
			return nil, errorf(apicode.InvalidQuery, "issue_before names %q more than once; each issue takes one before seq", key)
		}
		// Reuse both the nonnegative int64 parser and the int32 column bound of the issue route.
		// No after is requested, so last is unused and this validation reads no event sequence.
		read, err := ownerEventsReadOf(r, ownerEventsV2Query{Before: &raw}, 0)
		if err != nil {
			return nil, err
		}
		before[index] = *read.before
		cursors[index] = true
	}
	return before, nil
}

func (s *server) listEventPagesV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	query := v2Query[eventPagesV2Query](r)
	before, err := eventPageCursors(r, query)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	pages, err := s.readIssueEventPagesV2(r.Context(), s.requestReader(r), query, before)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, eventPagesV2{Pages: pages, EventsLimit: query.EventsLimit})
}

// Full readers need no masks, so their independent pages share one bounded statement.
// Restricted pages use the owner's reader so filtering cannot strand a projected page.
func (s *server) readIssueEventPagesV2(ctx context.Context, who model.Actor, query eventPagesV2Query, before []int64) ([]issueEventPageV2, error) {
	viewer, viewed := store.ViewerFrom(ctx)
	masked := viewed && !viewer.SeesEveryProject()
	if masked {
		return s.readRestrictedIssueEventPagesV2(ctx, who, query, before)
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select requested.ordinality::int, i.key is not null, page.seq, page.type, page.created_at, page.actor
		from unnest($1::text[], $2::bigint[]) with ordinality as requested(issue_key, before_seq, ordinality)
		left join issues i on i.key = requested.issue_key
		left join lateral (
			select e.seq, e.type, e.created_at, e.actor
			from events e
			where e.issue_key = i.key and e.seq < requested.before_seq
			order by e.seq desc limit $3
		) page on true
		order by requested.ordinality, page.seq desc
	`, query.Issue, before, query.EventsLimit)
	if err != nil {
		return nil, fmt.Errorf("read issue event pages: %w", err)
	}
	defer rows.Close()
	pages := make([]issueEventPageV2, len(query.Issue))
	indexes := make(map[string]int, len(query.Issue))
	for index, key := range query.Issue {
		pages[index] = issueEventPageV2{IssueKey: key, Events: []projectedIssueEventV2{}}
		indexes[key] = index
	}
	var events []model.Event
	var actors [][]byte
	for rows.Next() {
		var ordinal int
		var held bool
		var seq pgtype.Int4
		var kind pgtype.Text
		var createdAt pgtype.Timestamptz
		var actor []byte
		if err := rows.Scan(&ordinal, &held, &seq, &kind, &createdAt, &actor); err != nil {
			return nil, fmt.Errorf("scan issue event page: %w", err)
		}
		page := &pages[ordinal-1]
		if !held {
			page.Error = &issueEventPageErrorV2{Code: apicode.IssueNotFound.Name(), Error: "no issue " + page.IssueKey}
			continue
		}
		if !seq.Valid {
			continue
		}
		events = append(events, model.Event{
			IssueKey: &page.IssueKey, Seq: int(seq.Int32), Type: kind.String, CreatedAt: createdAt.Time,
		})
		actors = append(actors, actor)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read issue event page rows: %w", err)
	}
	// As in readEventRows, drain the rows before decoding the actors, releasing the connection
	// before JSON work. Use model.Actor rather than a second actor scanner or wire shape.
	for index, actor := range actors {
		if err := json.Unmarshal(actor, &events[index].Actor); err != nil {
			return nil, fmt.Errorf("decode event actor: %w", err)
		}
	}
	for _, event := range events {
		page := &pages[indexes[*event.IssueKey]]
		if len(page.Events) == 0 {
			page.Events = make([]projectedIssueEventV2, 0, query.EventsLimit)
		}
		page.Events = append(page.Events, projectedIssueEventV2{Seq: event.Seq, Type: event.Type, CreatedAt: event.CreatedAt, Actor: event.Actor})
	}
	return pages, nil
}

func (s *server) readRestrictedIssueEventPagesV2(ctx context.Context, who model.Actor, query eventPagesV2Query, before []int64) ([]issueEventPageV2, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select requested.ordinality::int, i.key is not null
		from unnest($1::text[]) with ordinality as requested(issue_key, ordinality)
		left join issues i on i.key = requested.issue_key
		order by requested.ordinality
	`, query.Issue)
	if err != nil {
		return nil, fmt.Errorf("read requested issues: %w", err)
	}
	defer rows.Close()
	pages := make([]issueEventPageV2, len(query.Issue))
	for rows.Next() {
		var ordinal int
		var held bool
		if err := rows.Scan(&ordinal, &held); err != nil {
			return nil, fmt.Errorf("scan requested issue: %w", err)
		}
		index := ordinal - 1
		pages[index] = issueEventPageV2{IssueKey: query.Issue[index], Events: []projectedIssueEventV2{}}
		if !held {
			pages[index].Error = &issueEventPageErrorV2{Code: apicode.IssueNotFound.Name(), Error: "no issue " + query.Issue[index]}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read requested issue rows: %w", err)
	}
	rows.Close()
	for index := range pages {
		page := &pages[index]
		if page.Error != nil {
			continue
		}
		options := eventListOptions{descending: true, limit: query.EventsLimit}
		if before[index] <= int64(maxIntegerColumn) {
			options.before, options.hasBefore = before[index], true
		}
		events, err := s.readEvents(ctx, who, issueOwner(page.IssueKey), options)
		if err != nil {
			return nil, err
		}
		page.Events = make([]projectedIssueEventV2, len(events))
		for index, event := range events {
			page.Events[index] = projectedIssueEventV2{Seq: event.Seq, Type: event.Type, CreatedAt: event.CreatedAt, Actor: event.Actor}
		}
	}
	return pages, nil
}
