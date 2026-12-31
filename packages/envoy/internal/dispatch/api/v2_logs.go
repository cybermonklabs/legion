package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var (
	eventIDPosition   = core.PositionFieldForAPI{Field: "id", Type: core.PositionInteger}
	sourceSeqPosition = core.PositionFieldForAPI{Field: "source_seq", Type: core.PositionInteger}
	dismissedPosition = core.PositionFieldForAPI{Field: "dismissed_at,thread_id", Type: core.PositionTimeAndID}
)

type eventLogV2Query struct {
	core.PageQuery `dispatch:"private"`
	After          *string        `query:"after"`
	Before         *string        `query:"before"`
	Sort           core.QuerySort `query:"sort" enum:"id" default:"id"`
}

type referencesV2Query struct {
	core.PageQuery `dispatch:"private"`
	To             string         `query:"to"`
	From           string         `query:"from"`
	Kind           []string       `query:"kind,comma"`
	DependencyKind string         `query:"dependency_kind" enum:"build,runtime"`
	After          *string        `query:"after"`
	Before         *string        `query:"before"`
	Sort           core.QuerySort `query:"sort" enum:"created_at,source_seq" default:"-created_at"`
}

type referencesV2 struct {
	Node                          core.GraphNodeRead `json:"node"`
	UnknownKinds                  []string           `json:"unknown_kinds,omitempty"`
	core.Page[core.GraphEdgeRead] `dispatch:"private"`
}

type referenceNodeV2Query struct {
	To string `query:"to" required:"true"`
}

type myThreadsV2Query struct {
	core.PageQuery `dispatch:"private"`
	Kind           []string `query:"kind,comma" enum:"reply,agent"`
	State          string   `query:"state" enum:"unread,inbox,dismissed" default:"unread"`
	After          *string  `query:"after"`
	Before         *string  `query:"before"`
	Issue          string   `query:"issue"`
	Artifact       string   `query:"artifact"`
}

type myThreadsV2 struct {
	core.LogPage[displaymodel.MyReplyRow] `dispatch:"private"`
	AsOf                                  time.Time `json:"as_of"`
}

func (s *server) listEventLogV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[eventLogV2Query](r)
	positions, err := core.IntegerPositions(query.After, query.Before, eventIDPosition.Field, s.HighestEventID(r.Context()))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	through, err := s.SinceHorizon(r.Context(), core.ReferencesSinceWait)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	order := core.LogOrder(r, query.Sort, eventIDPosition.Field, positions)
	after := int64(0)
	if positions.After != nil {
		after = *positions.After
	}
	arguments := []any{after, through}
	statement := core.EventLogSelect + ` where e.id > $1 and e.id <= $2`
	if positions.Before != nil {
		arguments = append(arguments, *positions.Before)
		statement += ` and e.id < $3`
	}
	caller := s.RequestReader(r)
	prefix, visible, arguments, err := eventLogRecordVisibility(r.Context(), caller, arguments)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	statement += visible
	arguments = append(arguments, query.Limit, query.Offset)
	statement += fmt.Sprintf(` order by e.id %s limit $%d offset $%d`, core.SqlDirection(order), len(arguments)-1, len(arguments))
	events, err := core.AnswerEvents(s.ReadEventLog(r.Context(), caller, prefix+statement, arguments...))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	core.AttachEventTrees(events, reader)
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, core.LogPage[model.Event]{Items: events, Total: nil, Limit: query.Limit, Offset: query.Offset})
}

const eventFeedV2Route = http.MethodGet + " /api/v2/issues/{key}/events"

func (s *server) eventFeedV2ETag(who model.Actor, basis eventFeedBasis, read core.OwnerEventsRead, sight string, trees bool) string {
	position := func(value *int64) string {
		if value == nil {
			return "none"
		}
		return strconv.FormatInt(*value, 10)
	}
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "version=v2\ncreated=%d\nlast_seq=%d\nafter=%s\nbefore=%s\ndescending=%t\nlimit=%d\noffset=%d\n",
		basis.createdAt.UnixMicro(), basis.lastSeq, position(read.After), position(read.Before), read.Sort.Descending, read.Page.Limit, read.Page.Offset)
	if sight != "" {
		_, _ = fmt.Fprintf(hash, "sight=%s\n", sight)
	}
	for _, id := range read.Ids {
		_, _ = fmt.Fprintf(hash, "id=%d\n", id)
	}
	writeReaderScopes(hash, who, basis.scopes)
	return s.ListETag(hash, trees)
}

func (s *server) listIssueEventsV2(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	query := core.V2Query[core.OwnerEventsV2Query](r)
	selection, arguments := "", []any{key}
	if chosen, err := core.OwnerEventsReadOf(r, query, core.MaxIntegerColumn); err == nil {
		if selection, _, arguments, _, err = core.OwnerEventsPage(r.Context(), core.IssueOwner(key), chosen); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	basis, err := s.issueEventBasis(r.Context(), selection, arguments)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !basis.held {
		s.WriteHandlerError(w, r, core.Errorf(apicode.IssueNotFound, "no issue %s", key))
		return
	}
	read, err := core.OwnerEventsReadOf(r, query, int64(basis.lastSeq))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees := texttrees.Wanted(r)
	_, limited := core.RestrictedPersonViewer(r.Context())
	var kept core.ListAnswerKey
	if !limited {
		kept = core.ListAnswerKeyFor(r, eventFeedV2Route, key, "")
		kept.Etag = s.eventFeedV2ETag(who, basis, read, kept.Sight, trees)
		if core.AnswerNotModified(w, r, kept.Etag) {
			return
		}
		if s.ListAnswers.Answer(w, kept) {
			return
		}
	}
	events, err := s.ReadOwnerEventsV2(r.Context(), s.RequestReader(r), core.IssueOwner(key), read)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), trees)
	core.AttachEventTrees(events.Items, reader)
	reader.Resolve()
	if limited {
		w.Header().Set("Cache-Control", "private, no-store")
		core.WriteJSON(w, http.StatusOK, core.ScopedEventPage(events))
		return
	}
	encoded, err := core.EncodeListAnswer(core.ScopedEventPage(events))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteListAnswer(w, kept, encoded, true)
}

func (s *server) listArtifactEventsV2(w http.ResponseWriter, r *http.Request) {
	artifact, owner, err := s.documentOwnerFromRequest(r.Context(), s.Deps.Store.Pool, r, core.ReadsDeleted)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var lastSeq int64
	if err := s.Deps.Store.Pool.QueryRow(r.Context(), `select last_seq from artifacts where id = $1`, artifact.ID).Scan(&lastSeq); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			s.WriteHandlerError(w, r, core.Errorf(apicode.ArtifactNotFound, "no document %s", artifact.ID))
			return
		}
		s.WriteHandlerError(w, r, fmt.Errorf("read the document's event sequence: %w", err))
		return
	}
	read, err := core.OwnerEventsReadOf(r, core.V2Query[core.OwnerEventsV2Query](r), lastSeq)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	events, err := s.ReadOwnerEventsV2(r.Context(), s.RequestReader(r), owner, read)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	core.AttachEventTrees(events.Items, reader)
	reader.Resolve()
	if _, limited := core.RestrictedPersonViewer(r.Context()); limited {
		w.Header().Set("Cache-Control", "private, no-store")
	}
	core.WriteJSON(w, http.StatusOK, core.ScopedEventPage(events))
}

func (s *server) listReferencesV2(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	query := core.V2Query[referencesV2Query](r)
	edgeQuery, ref, unknownKinds, err := referencesQueryFor(query.To, query.From, strings.Join(query.Kind, ","), s.Deps.Origins)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	positions, err := core.IntegerPositions(query.After, query.Before, sourceSeqPosition.Field, s.HighestEventID(r.Context()))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	edgeQuery.Since, edgeQuery.DependencyKind = positions.After, query.DependencyKind
	answer, ok := s.readReferences(w, r, actor, edgeQuery, ref, unknownKinds, human, false)
	if !ok {
		return
	}
	edges := answer.Edges
	if positions.Before != nil {
		edges = slices.DeleteFunc(edges, func(edge core.GraphEdgeRead) bool {
			return edge.SourceSeq == nil || *edge.SourceSeq >= *positions.Before
		})
	}
	sortReferenceEdges(edges, core.LogOrder(r, query.Sort, sourceSeqPosition.Field, positions))
	core.WriteJSON(w, http.StatusOK, referencesV2{Node: answer.Node, UnknownKinds: answer.UnknownKinds, Page: core.PageOf(edges, query.PageQuery)})
}

func (s *server) getReferenceNodeV2(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	to := core.V2Query[referenceNodeV2Query](r).To
	if strings.TrimSpace(to) == "" {
		core.WriteError(w, r, apicode.InvalidReference, "to is required")
		return
	}
	query, ref, _, err := referencesQueryFor(to, "", "", s.Deps.Origins)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer, ok := s.readReferences(w, r, actor, query, ref, nil, human, true)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, answer.Node)
}

func sortReferenceEdges(edges []core.GraphEdgeRead, sort core.QuerySort) {
	switch {
	case sort.Field == "created_at" && !sort.Descending:
		slices.Reverse(edges)
	case sort.Field == "source_seq":
		slices.SortStableFunc(edges, func(left, right core.GraphEdgeRead) int {
			switch {
			case left.SourceSeq == nil || right.SourceSeq == nil:
				return core.BoolOrder(left.SourceSeq == nil, right.SourceSeq == nil)
			case sort.Descending:
				return cmp.Compare(*right.SourceSeq, *left.SourceSeq)
			}
			return cmp.Compare(*left.SourceSeq, *right.SourceSeq)
		})
	}
}

func (s *server) listMyThreadsV2(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	query := core.V2Query[myThreadsV2Query](r)
	reply, agent, err := parseThreadKinds(query.Kind)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !reply && !agent {
		reply = true
	}
	issue, artifact, err := parseThreadOwner(query.Issue, query.Artifact)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var from, after *myRepliesCursor
	for _, position := range []struct {
		name string
		raw  *string
		into **myRepliesCursor
	}{{"after", query.After, &after}, {"before", query.Before, &from}} {
		if position.raw == nil {
			continue
		}
		if query.State != myRepliesStateDismissed {
			s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidQuery,
				"%s reads the dismissed threads alone, state=%s, which are ordered by when each was dismissed", position.name, myRepliesStateDismissed))
			return
		}
		if *position.into, err = dismissedThreadPosition(position.name, *position.raw); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	limit := query.Limit
	response, err := s.readMyReplies(r, caller, myRepliesRead{
		reply: reply, agent: agent, state: query.State,
		limit: &limit, offset: query.Offset, from: from, after: after, issue: issue, artifact: artifact,
		trees:    texttrees.Wanted(r),
		afterRaw: core.Deref(query.After),
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := myThreadsV2{LogPage: core.LogPage[displaymodel.MyReplyRow]{Items: response.Rows, Limit: query.Limit, Offset: query.Offset}, AsOf: response.AsOf}
	if query.State != myRepliesStateDismissed {
		answer.Total = &response.Total
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func dismissedThreadPosition(name, raw string) (*myRepliesCursor, error) {
	at, thread, found := strings.Cut(raw, ",")
	refusal := core.Errorf(apicode.PositionInvalid,
		"%s reads the dismissed threads' %s, an RFC3339 time and a thread id joined by a comma; %q is none", name, dismissedPosition.Field, raw)
	if !found {
		return nil, refusal
	}
	if _, err := time.Parse(time.RFC3339Nano, at); err != nil {
		return nil, refusal
	}
	parsed, err := uuid.Parse(thread)
	if err != nil {
		return nil, refusal
	}
	return &myRepliesCursor{at: at, thread: parsed.String()}, nil
}

func dismissedAfterWritten(ctx context.Context, tx pgx.Tx, login, raw string, after *myRepliesCursor, visibility []byte) error {
	var reached bool
	if err := tx.QueryRow(ctx, myDismissedReachesQuery, login, after.at, after.thread, visibility).Scan(&reached); err != nil {
		return fmt.Errorf("read the newest dismissal of %s: %w", login, err)
	}
	if !reached {
		return core.Errorf(apicode.PositionInvalid,
			"after is %q, above this log's last %s: no thread has been dismissed at or after it", raw, dismissedPosition.Field)
	}
	return nil
}
