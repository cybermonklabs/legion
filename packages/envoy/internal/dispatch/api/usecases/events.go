package usecases

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/events"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// EventOperations binds the operations of the event log to handlers that run on the server that server
// answers.
func EventOperations(server func() *core.Server) []routing.Binding {
	handle := eventHandlers{server}
	return []routing.Binding{routing.Bind(events.List, handle.list, routing.Hooks{})}
}

type eventHandlers struct{ server func() *core.Server }

func (h eventHandlers) list(ctx context.Context, in *events.ListInput) (*events.ListAnswer, error) {
	s := h.server()
	ofOwner := in.Issue.Set || in.Artifact.Set
	if viewer, held := core.ViewerFrom(ctx); held && !ofOwner {
		if err := wholeLogRefusal(viewer); err != nil {
			return nil, err
		}
	}
	query, err := eventListQuery(in)
	if err != nil {
		return nil, err
	}
	_, past := asof.CutFrom(ctx)
	if !past && !ofOwner && query.After != nil {
		highest, err := s.HighestEventID(ctx)()
		if err != nil {
			return nil, err
		}
		if err := core.AfterWithin(*query.After, highest, "id"); err != nil {
			return nil, err
		}
	}
	log, through := &apiaccess.Server{Server: s}, int64(math.MaxInt64)
	if !ofOwner && len(query.IDs) == 0 {
		if through, err = log.EventLogEnd(ctx); err != nil {
			return nil, err
		}
	}
	request, _ := routing.RequestOf(ctx)
	trees := request.Headers.Get(texttrees.Header) == "1"
	begun := s.Hooks.BeginListRead()
	var rows core.EventRows
	var key core.ListAnswerKey
	var page []model.Event
	var last *model.Event
	answer, answered := &events.ListAnswer{}, false
	if err := asof.InSnapshot(ctx, s.Deps.Store.Pool, func(tx pgx.Tx) error {
		seen, owner, err := h.eventsOwner(ctx, tx, in)
		if err != nil {
			return err
		}
		ctx = seen
		if owner == nil {
			if rows, err = log.ReadEventLogPage(ctx, tx, through, query); err != nil || !past {
				return err
			}
			page, last, err = s.EventPageIn(ctx, tx, rows, query.Limit)
			return err
		}
		_, limited := core.RestrictedPersonViewer(ctx)
		if in.Issue.Set && !limited && !past {
			key, err = (&issues.Server{Server: s}).EventListKey(ctx, tx, in.Issue.Value, query, in.Address().Query(), trees, begun)
			if err != nil {
				return err
			}
			answer.ETag = core.SightedTag(ctx, key.Etag)
			if core.IfNoneMatchMatches(request.Headers.Values("If-None-Match"), answer.ETag) {
				answer.Status, answer.Body, answered = http.StatusNotModified, []byte(nil), true
				return nil
			}
			if kept, held := s.ListAnswers.Kept(key); held {
				answer.ContentType, answer.Body, answered = "application/json", []byte(kept), true
				return nil
			}
		}
		if rows, err = s.ReadOwnerEventRows(ctx, tx, *owner, query); err != nil || !past {
			return err
		}
		page, last, err = s.EventPageIn(ctx, tx, rows, query.Limit)
		return err
	}); err != nil {
		return nil, err
	}
	if answered {
		return answer, nil
	}
	if !past {
		if page, last, err = s.EventPageOf(ctx, rows, query.Limit); err != nil {
			return nil, err
		}
	}
	list := events.EventList{Items: s.ScopedEventsOf(ctx, page, trees), Limit: query.Limit, Offset: query.Offset}
	if last != nil {
		next := nextEvents(in.Address(), query, last)
		list.Next = &next
	}
	if key.Etag != "" {
		answer.ContentType = "application/json"
		answer.Body, err = s.KeepListAnswer(key, list)
		return answer, err
	}
	answer.Body = list
	if _, limited := core.RestrictedPersonViewer(ctx); limited {
		answer.CacheControl = "private, no-store"
	}
	return answer, nil
}

// eventsOwner is whose events in asks for, and nil for the whole log. It refuses an owner that is not
// there or that the caller does not see in the snapshot of q. The context that it returns holds what
// they see there, for the reads that follow in q.
func (h eventHandlers) eventsOwner(ctx context.Context, q core.Queryer, in *events.ListInput) (context.Context, *core.Owner, error) {
	s := h.server()
	switch {
	case in.Issue.Set:
		ctx, err := apiaccess.SeenIssueV2(ctx, q, core.StepPath{"key": in.Issue.Value})
		owner := core.IssueOwner(in.Issue.Value)
		return ctx, &owner, err
	case in.Artifact.Set:
		id, err := requestkit.Of(s).ItemID(ctx, q, routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound}, in.Artifact.Value)
		if err != nil {
			return ctx, nil, err
		}
		ctx, err := apiaccess.SeenDocumentV2(ctx, q, core.StepPath{"id": id})
		if err != nil {
			return ctx, nil, err
		}
		_, owner, err := s.DocumentOwnerOf(ctx, q, id, core.ApiV2, core.ReadsDeleted)
		return ctx, &owner, err
	}
	ctx, viewer, err := core.SnapshotViewerOf(ctx, q)
	if err == nil {
		err = wholeLogRefusal(viewer)
	}
	return ctx, nil, err
}

func wholeLogRefusal(viewer model.Viewer) error {
	return core.FullMemberRefusal("GET /api/v2/events is served to no restricted member", viewer)
}

func eventListQuery(in *events.ListInput) (core.EventsQuery, error) {
	sent, ofOwner := in.Address().Query(), in.Issue.Set || in.Artifact.Set
	for _, pair := range []struct {
		wrong        bool
		key, message string
	}{
		{in.Issue.Set && in.Artifact.Set, "issue", "issue cannot be combined with artifact"},
		{in.After.Set && in.AfterSeq.Set, "after", "after cannot be combined with after_seq"},
		{ofOwner && sent.Has("offset"), "offset", "offset cannot be combined with issue or artifact"},
		{!ofOwner && in.AfterSeq.Set, "after_seq", "after_seq is taken only with issue or artifact"},
		{!ofOwner && sent.Has("types"), "types", "types is taken only with issue or artifact"},
		{!ofOwner && sent.Has("exclude_types"), "exclude_types", "exclude_types is taken only with issue or artifact"},
	} {
		if pair.wrong {
			return core.EventsQuery{}, apicode.RefuseInput(pair.key, apicode.InvalidInput, "%s", pair.message)
		}
	}
	query := core.EventsQuery{IDs: in.IDs, Sort: routing.QuerySort{Field: "id", Descending: in.Sort == "-id"}, Limit: in.Limit, Offset: in.Offset}
	if ofOwner && !sent.Has("limit") {
		query.Limit = events.MaxOwnerPage
	}
	if ofOwner && query.Limit > events.MaxOwnerPage {
		return core.EventsQuery{}, core.Errorf(apicode.InvalidLimit, "limit must be one integer from 1 to %d", events.MaxOwnerPage)
	}
	for _, position := range []struct {
		name, field string
		sent        routing.Optional[string]
		into        **int64
	}{{"after", "id", in.After, &query.After}, {"before", "id", in.Before, &query.Before}, {"after_seq", "seq", in.AfterSeq, &query.AfterSeq}} {
		if !position.sent.Set {
			continue
		}
		place, err := core.IntegerPosition(position.name, position.sent.Value, position.field)
		if err == nil && position.field == core.SeqPosition.Field {
			err = core.SeqWithin(position.name, place)
		}
		if err != nil {
			return core.EventsQuery{}, err
		}
		*position.into = &place
	}
	if !sent.Has("sort") {
		query.Sort.Descending = in.Before.Set && !in.After.Set && !in.AfterSeq.Set
	}
	if err := core.EventListIDs(in.IDs); err != nil {
		return core.EventsQuery{}, err
	}
	var err error
	if query.Types, err = core.EventListTypes("types", in.Types); err != nil {
		return core.EventsQuery{}, err
	}
	query.ExcludeTypes, err = core.EventListTypes("exclude_types", in.ExcludeTypes)
	return query, err
}

func nextEvents(address *url.URL, query core.EventsQuery, last *model.Event) string {
	key, place := "after", last.ID
	switch {
	case query.Sort.Descending:
		key = "before"
	case query.AfterSeq != nil:
		key, place = "after_seq", int64(last.Seq)
	}
	return continuation.CursorTarget(address.EscapedPath(), address.Query(), key, strconv.FormatInt(place, 10))
}
