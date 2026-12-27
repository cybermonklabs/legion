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
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var (
	undeclaredKeyRefusal = apicode.Refusal{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown}
	limitRefusal         = apicode.Refusal{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidLimit}
	offsetRefusal        = apicode.Refusal{Condition: apicode.OffsetOutOfBounds, Code: apicode.InvalidOffset}
	positionRefusal      = apicode.Refusal{Condition: apicode.PositionMalformed, Code: apicode.PositionInvalid}
)

func listRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{undeclaredKeyRefusal, limitRefusal, offsetRefusal}, more...)
}

var (
	seqPosition       = positionField{Field: "seq", Type: positionInteger}
	eventIDPosition   = positionField{Field: "id", Type: positionInteger}
	sourceSeqPosition = positionField{Field: "source_seq", Type: positionInteger}
	dismissedPosition = positionField{Field: "dismissed_at,thread_id", Type: positionTimeAndID}
)

const ownerLogText = "Position: seq, each event's place in its owner's log. after=<seq> keeps the events above it and " +
	"before=<seq> those below it, both together a window; ids=<id>,<id>... (event ids, at most 50) keeps those events alone. " +
	"sort=seq (the default, oldest first) or -seq; with no sort, a before alone reads down from it, newest first, so a before " +
	"past the last seq answers the newest page. limit 1 to 200 (default 200) and offset; total " +
	"the exact count of the events the filters keep. An after above the log's last seq, or an after or a before that is no " +
	"integer from 0 to 2147483647 (the largest seq the store holds), is 400 POSITION_INVALID naming the parameter and " +
	"seq; more than 50 ids is 400 INVALID_QUERY."

type eventLogV2Query struct {
	pageQuery
	After  *string   `query:"after"`
	Before *string   `query:"before"`
	Sort   querySort `query:"sort" enum:"id" default:"id"`
}

type ownerEventsV2Query struct {
	pageQuery
	After  *string   `query:"after"`
	Before *string   `query:"before"`
	IDs    []int64   `query:"ids,comma" min:"1"`
	Sort   querySort `query:"sort" enum:"seq" default:"seq"`
}

const maxEventIDs = 50

type referencesV2Query struct {
	pageQuery
	To             string    `query:"to"`
	From           string    `query:"from"`
	Kind           []string  `query:"kind,comma"`
	DependencyKind string    `query:"dependency_kind" enum:"build,runtime"`
	After          *string   `query:"after"`
	Before         *string   `query:"before"`
	Sort           querySort `query:"sort" enum:"created_at,source_seq" default:"-created_at"`
}

type referencesV2 struct {
	Node         graphNodeRead `json:"node"`
	UnknownKinds []string      `json:"unknown_kinds,omitempty"`
	page[graphEdgeRead]
}

type myThreadsV2Query struct {
	pageQuery
	Kind     []string `query:"kind,comma" enum:"reply,agent"`
	State    string   `query:"state" enum:"unread,inbox,dismissed" default:"unread"`
	After    *string  `query:"after"`
	Before   *string  `query:"before"`
	Issue    string   `query:"issue"`
	Artifact string   `query:"artifact"`
}

type myThreadsV2 struct {
	logPage[displaymodel.MyReplyRow]
	AsOf time.Time `json:"as_of"`
}

type logPositions struct {
	after, before *int64
}

func integerPositions(after, before *string, field string, last func() (int64, error)) (logPositions, error) {
	var positions logPositions
	for _, position := range []struct {
		name string
		raw  *string
		into **int64
	}{{"after", after, &positions.after}, {"before", before, &positions.before}} {
		if position.raw == nil {
			continue
		}
		value, err := strconv.ParseInt(*position.raw, 10, 64)
		if err != nil || value < 0 {
			return logPositions{}, errorf(apicode.PositionInvalid,
				"%s reads this log's %s, an integer of 0 or more; %q is none", position.name, field, *position.raw)
		}
		*position.into = &value
	}
	if positions.after == nil {
		return positions, nil
	}
	highest, err := last()
	if err != nil {
		return logPositions{}, err
	}
	if *positions.after > highest {
		return logPositions{}, errorf(apicode.PositionInvalid,
			"after is %d, above this log's last %s, %d: no %s above it has been written", *positions.after, field, highest, field)
	}
	return positions, nil
}

func knownPosition(last int64) func() (int64, error) {
	return func() (int64, error) { return last, nil }
}

func (s *server) highestEventID(ctx context.Context) func() (int64, error) {
	return func() (int64, error) {
		var highest int64
		if err := s.deps.Store.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&highest); err != nil {
			return 0, fmt.Errorf("read the highest event id: %w", err)
		}
		return highest, nil
	}
}

func logOrder(r *http.Request, sort querySort, field string, positions logPositions) querySort {
	if decoded, ok := decodedV2(r); ok {
		if _, named := decoded.values["sort"]; named {
			return sort
		}
	}
	switch {
	case positions.after != nil:
		return querySort{Field: field}
	case positions.before != nil:
		return querySort{Field: field, Descending: true}
	}
	return sort
}

func sqlDirection(sort querySort) string {
	if sort.Descending {
		return "desc"
	}
	return "asc"
}

func (s *server) listEventLogV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	query := v2Query[eventLogV2Query](r)
	positions, err := integerPositions(query.After, query.Before, eventIDPosition.Field, s.highestEventID(r.Context()))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	through, err := s.sinceHorizon(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	order := logOrder(r, query.Sort, eventIDPosition.Field, positions)
	after := int64(0)
	if positions.after != nil {
		after = *positions.after
	}
	arguments := []any{after, through}
	statement := eventSelect + ` where e.id > $1 and e.id <= $2`
	if positions.before != nil {
		arguments = append(arguments, *positions.before)
		statement += ` and e.id < $3`
	}
	arguments = append(arguments, query.Limit, query.Offset)
	statement += fmt.Sprintf(` order by e.id %s limit $%d offset $%d`, sqlDirection(order), len(arguments)-1, len(arguments))
	events, err := s.readEventRows(r.Context(), s.requestReader(r), statement, arguments...)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	attachEventTrees(events, reader)
	reader.resolve()
	WriteJSON(w, http.StatusOK, logPage[model.Event]{Items: events, Total: nil, Limit: query.Limit, Offset: query.Offset})
}

type ownerEventsRead struct {
	logPositions
	ids  []int64
	sort querySort
	page pageQuery
}

func ownerEventsReadOf(r *http.Request, query ownerEventsV2Query, last int64) (ownerEventsRead, error) {
	positions, err := integerPositions(query.After, query.Before, seqPosition.Field, knownPosition(last))
	if err != nil {
		return ownerEventsRead{}, err
	}
	for _, position := range []struct {
		name  string
		value *int64
	}{{"after", positions.after}, {"before", positions.before}} {
		if position.value != nil && !fitsIntegerColumn(*position.value) {
			return ownerEventsRead{}, errorf(apicode.PositionInvalid,
				"%s reads this log's %s, an integer from 0 to %d; %d is none", position.name, seqPosition.Field, maxIntegerColumn, *position.value)
		}
	}
	if len(query.IDs) > maxEventIDs {
		return ownerEventsRead{}, errorf(apicode.InvalidQuery, "ids names %d events; it names at most %d", len(query.IDs), maxEventIDs)
	}
	return ownerEventsRead{
		logPositions: positions, ids: query.IDs,
		sort: logOrder(r, query.Sort, seqPosition.Field, positions), page: query.pageQuery,
	}, nil
}

func ownerEventsPage(ctx context.Context, owner owner, read ownerEventsRead) (page, where string, pageArguments, whereArguments []any, err error) {
	var arguments []any
	argument := func(value any) string {
		arguments = append(arguments, value)
		return "$" + strconv.Itoa(len(arguments))
	}
	var conditions []string
	switch {
	case owner.IssueKey != nil:
		conditions = append(conditions, "e.issue_key = "+argument(*owner.IssueKey))
	case owner.ArtifactID != nil:
		conditions = append(conditions, "e.artifact_id = "+argument(*owner.ArtifactID))
	default:
		return "", "", nil, nil, errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
	}
	if read.after != nil {
		conditions = append(conditions, "e.seq > "+argument(*read.after))
	}
	if read.before != nil {
		conditions = append(conditions, "e.seq < "+argument(*read.before))
	}
	if len(read.ids) > 0 {
		conditions = append(conditions, "e.id = any("+argument(read.ids)+")")
	}
	where = ` where ` + strings.Join(conditions, " and ")
	if owner.IssueKey != nil {
		visible, bound := childEventVisibility(ctx, arguments)
		where, arguments = where+visible, bound
	}
	whereArguments = arguments[:len(arguments):len(arguments)]
	page = where + ` order by e.seq ` + sqlDirection(read.sort) +
		` limit ` + argument(read.page.Limit) + ` offset ` + argument(read.page.Offset)
	return page, where, arguments, whereArguments, nil
}

func (s *server) readOwnerEventsV2(ctx context.Context, who model.Actor, owner owner, read ownerEventsRead) (page[model.Event], error) {
	selection, where, arguments, counted, err := ownerEventsPage(ctx, owner, read)
	if err != nil {
		return page[model.Event]{}, err
	}
	var total int
	if err := s.scopeCacheQueryer(ctx).QueryRow(ctx, `select count(*) from events e`+where, counted...).Scan(&total); err != nil {
		return page[model.Event]{}, fmt.Errorf("count the owner's events: %w", err)
	}
	argument, err := scopeReadArgument(ctx, who)
	if err != nil {
		return page[model.Event]{}, err
	}
	arguments = append(arguments, argument)
	events, err := s.readEventPage(ctx, who, true, eventScopedSelect.at(len(arguments))+selection, arguments...)
	if err != nil {
		return page[model.Event]{}, err
	}
	return newPage(events, total, read.page), nil
}

const eventFeedV2Route = http.MethodGet + " /api/v2/issues/{key}/events"

func (s *server) eventFeedV2ETag(who model.Actor, basis eventFeedBasis, read ownerEventsRead, sight string, trees bool) string {
	position := func(value *int64) string {
		if value == nil {
			return "none"
		}
		return strconv.FormatInt(*value, 10)
	}
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "version=v2\ncreated=%d\nlast_seq=%d\nafter=%s\nbefore=%s\ndescending=%t\nlimit=%d\noffset=%d\n",
		basis.createdAt.UnixMicro(), basis.lastSeq, position(read.after), position(read.before), read.sort.Descending, read.page.Limit, read.page.Offset)
	if sight != "" {
		_, _ = fmt.Fprintf(hash, "sight=%s\n", sight)
	}
	for _, id := range read.ids {
		_, _ = fmt.Fprintf(hash, "id=%d\n", id)
	}
	writeReaderScopes(hash, who, basis.scopes)
	return s.listETag(hash, trees)
}

func (s *server) listIssueEventsV2(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	query := v2Query[ownerEventsV2Query](r)
	selection, arguments := "", []any{key}
	if chosen, err := ownerEventsReadOf(r, query, maxIntegerColumn); err == nil {
		if selection, _, arguments, _, err = ownerEventsPage(withEventBasisViewer(r.Context()), issueOwner(key), chosen); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	basis, err := s.issueEventBasis(r.Context(), selection, arguments)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	validation, err := cacheViewerContext(r.Context(), basis.viewer)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !basis.held {
		s.writeHandlerError(w, r, errorf(apicode.IssueNotFound, "no issue %s", key))
		return
	}
	read, err := ownerEventsReadOf(r, query, int64(basis.lastSeq))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	trees := wantsDisplayTrees(r)
	_, limited := restrictedPersonViewer(validation)
	var kept listAnswerKey
	if !limited {
		kept = listAnswerKeyFor(r.WithContext(validation), eventFeedV2Route, key, "")
		kept.etag = s.eventFeedV2ETag(scopeCacheReader(validation, who), basis, read, kept.sight, trees)
		if answerNotModified(w, r, kept.etag) {
			return
		}
		if s.listAnswers.answer(w, kept) {
			return
		}
	}
	basis, items, missCtx, err := s.readScopedIssueEventPage(r.Context(), s.requestReader(r), selection, read.sort.Descending, arguments)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !basis.held {
		s.writeHandlerError(w, r, errorf(apicode.IssueNotFound, "no issue %s", key))
		return
	}
	r = r.WithContext(missCtx)
	if read, err = ownerEventsReadOf(r, query, int64(basis.lastSeq)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	_, limited = restrictedPersonViewer(missCtx)
	if !limited {
		kept = listAnswerKeyFor(r, eventFeedV2Route, key, "")
		kept.etag = s.eventFeedV2ETag(scopeCacheReader(missCtx, who), basis, read, kept.sight, trees)
		w.Header().Set("ETag", kept.etag)
	}
	_, where, _, counted, err := ownerEventsPage(missCtx, issueOwner(key), read)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	counted = append(slices.Clip(counted), basis.lastSeq)
	var total int
	if err := s.deps.Store.Pool.QueryRow(missCtx,
		`select count(*) from events e`+where+` and e.seq <= $`+strconv.Itoa(len(counted)), counted...).Scan(&total); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("count the owner's events: %w", err))
		return
	}
	events := newPage(items, total, read.page)
	reader := s.readDisplayTrees(r.Context(), trees)
	attachEventTrees(events.Items, reader)
	reader.resolve()
	if limited {
		// The validation read may have tagged the answer for the viewer before it became limited.
		w.Header().Del("ETag")
		w.Header().Set("Cache-Control", "private, no-store")
		WriteJSON(w, http.StatusOK, scopedEventPage(events))
		return
	}
	encoded, err := encodeListAnswer(scopedEventPage(events))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeListAnswer(w, kept, encoded, basis.stored)
}

func (s *server) listArtifactEventsV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	artifact, owner, err := s.documentOwnerFromRequest(r.Context(), s.deps.Store.Pool, r, readsDeleted)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var lastSeq int64
	if err := s.deps.Store.Pool.QueryRow(r.Context(), `select last_seq from artifacts where id = $1`, artifact.ID).Scan(&lastSeq); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			s.writeHandlerError(w, r, errorf(apicode.ArtifactNotFound, "no document %s", artifact.ID))
			return
		}
		s.writeHandlerError(w, r, fmt.Errorf("read the document's event sequence: %w", err))
		return
	}
	read, err := ownerEventsReadOf(r, v2Query[ownerEventsV2Query](r), lastSeq)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	events, err := s.readOwnerEventsV2(r.Context(), s.requestReader(r), owner, read)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	attachEventTrees(events.Items, reader)
	reader.resolve()
	if _, limited := restrictedPersonViewer(r.Context()); limited {
		w.Header().Set("Cache-Control", "private, no-store")
	}
	WriteJSON(w, http.StatusOK, scopedEventPage(events))
}

func (s *server) listReferencesV2(w http.ResponseWriter, r *http.Request) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	query := v2Query[referencesV2Query](r)
	edgeQuery, ref, unknownKinds, err := referencesQueryFor(query.To, query.From, strings.Join(query.Kind, ","), s.deps.Origins)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	positions, err := integerPositions(query.After, query.Before, sourceSeqPosition.Field, s.highestEventID(r.Context()))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	edgeQuery.Since, edgeQuery.DependencyKind = positions.after, query.DependencyKind
	answer, ok := s.readReferences(w, r, actor, edgeQuery, ref, unknownKinds, human, false)
	if !ok {
		return
	}
	edges := answer.Edges
	if positions.before != nil {
		edges = slices.DeleteFunc(edges, func(edge graphEdgeRead) bool {
			return edge.SourceSeq == nil || *edge.SourceSeq >= *positions.before
		})
	}
	sortReferenceEdges(edges, logOrder(r, query.Sort, sourceSeqPosition.Field, positions))
	WriteJSON(w, http.StatusOK, referencesV2{Node: answer.Node, UnknownKinds: answer.UnknownKinds, page: pageOf(edges, query.pageQuery)})
}

func sortReferenceEdges(edges []graphEdgeRead, sort querySort) {
	switch {
	case sort.Field == "created_at" && !sort.Descending:
		slices.Reverse(edges)
	case sort.Field == "source_seq":
		slices.SortStableFunc(edges, func(left, right graphEdgeRead) int {
			switch {
			case left.SourceSeq == nil || right.SourceSeq == nil:
				return boolOrder(left.SourceSeq == nil, right.SourceSeq == nil)
			case sort.Descending:
				return cmp.Compare(*right.SourceSeq, *left.SourceSeq)
			}
			return cmp.Compare(*left.SourceSeq, *right.SourceSeq)
		})
	}
}

func boolOrder(left, right bool) int {
	switch {
	case left == right:
		return 0
	case left:
		return 1
	}
	return -1
}

func (s *server) listMyThreadsV2(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	query := v2Query[myThreadsV2Query](r)
	reply, agent, err := parseThreadKinds(query.Kind)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !reply && !agent {
		reply = true
	}
	issue, artifact, err := parseThreadOwner(query.Issue, query.Artifact)
	if err != nil {
		s.writeHandlerError(w, r, err)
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
			s.writeHandlerError(w, r, errorf(apicode.InvalidQuery,
				"%s reads the dismissed threads alone, state=%s, which are ordered by when each was dismissed", position.name, myRepliesStateDismissed))
			return
		}
		if *position.into, err = dismissedThreadPosition(position.name, *position.raw); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	limit := query.Limit
	response, err := s.readMyReplies(r, caller, myRepliesRead{
		reply: reply, agent: agent, state: query.State,
		limit: &limit, offset: query.Offset, from: from, after: after, issue: issue, artifact: artifact,
		trees:    wantsDisplayTrees(r),
		afterRaw: deref(query.After),
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer := myThreadsV2{logPage: logPage[displaymodel.MyReplyRow]{Items: response.Rows, Limit: query.Limit, Offset: query.Offset}, AsOf: response.AsOf}
	if query.State != myRepliesStateDismissed {
		answer.Total = &response.Total
	}
	WriteJSON(w, http.StatusOK, answer)
}

func dismissedThreadPosition(name, raw string) (*myRepliesCursor, error) {
	at, thread, found := strings.Cut(raw, ",")
	refusal := errorf(apicode.PositionInvalid,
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
		return errorf(apicode.PositionInvalid,
			"after is %q, above this log's last %s: no thread has been dismissed at or after it", raw, dismissedPosition.Field)
	}
	return nil
}
