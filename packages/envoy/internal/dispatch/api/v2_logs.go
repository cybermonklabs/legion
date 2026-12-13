package api

// v2_logs.go is logs of /api/v2 (R5 of dispatch://INFRA-4071/spec): the
// global event log, an issue's and a project document's event logs, the reference graph's edges of
// one node, and the caller's Inbox threads; a post's corrections are
// v2_threads.go's (correctionPosition). Each is a list with one position field, which its row
// names (routeRow.Position) and its index entry and description carry: after and before read that
// field (the references are in created_at order, newest first, unless sort names another order or,
// with no sort, an after reads up source_seq and a before alone down it; the caller's threads take
// a position under state=dismissed alone), and a value that is no position of it, or an after
// above the last one the log has written, is 400 POSITION_INVALID naming the parameter and the
// field. Each takes limit and offset beside them, and answers the envelope with its exact total -
// but the global event log and the caller's dismissed threads, whose total is null (logPage):
// counting the global log costs about ten times its page for a reader near the oldest event, and
// counting the dismissed threads is a count of every thread the caller has ever dismissed.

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
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// The refusals a /api/v2 read of a list declares, one code per condition (R7): a query key the
// route does not declare, and a limit or an offset outside the route's bounds (R4, R1.4); and a
// log's position that names none of its positions (R5).
var (
	undeclaredKeyRefusal = apicode.Refusal{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown}
	limitRefusal         = apicode.Refusal{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidLimit}
	offsetRefusal        = apicode.Refusal{Condition: apicode.OffsetOutOfBounds, Code: apicode.InvalidOffset}
	positionRefusal      = apicode.Refusal{Condition: apicode.PositionMalformed, Code: apicode.PositionInvalid}
)

// listRefusals are the refusals of a list route, with the route's own after them.
func listRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{undeclaredKeyRefusal, limitRefusal, offsetRefusal}, more...)
}

// The position fields of this file's logs (R5; a post's corrections read correctionPosition,
// v2_threads.go): an owner's events by seq, the global log by id, the references by source_seq,
// each mention's publication position, and the caller's dismissed threads by when each was
// dismissed, ties broken by the thread's id.
var (
	seqPosition       = positionField{Field: "seq", Type: positionInteger}
	eventIDPosition   = positionField{Field: "id", Type: positionInteger}
	sourceSeqPosition = positionField{Field: "source_seq", Type: positionInteger}
	dismissedPosition = positionField{Field: "dismissed_at,thread_id", Type: positionTimeAndID}
)

// ownerLogText is what the descriptions of an issue's and a document's event log say alike: the
// position, the filters, the order, the bounds and the refusal of a position.
const ownerLogText = "Position: seq, each event's place in its owner's log. after=<seq> keeps the events above it and " +
	"before=<seq> those below it, both together a window; ids=<id>,<id>... (event ids, at most 50) keeps those events alone. " +
	"sort=seq (the default, oldest first) or -seq; with no sort, a before alone reads down from it, newest first, so a before " +
	"past the last seq answers the newest page. limit 1 to 200 (default 200) and offset; total " +
	"the exact count of the events the filters keep. An after above the log's last seq, or an after or a before that is no " +
	"integer from 0 to 2147483647 (the largest seq the store holds), is 400 POSITION_INVALID naming the parameter and " +
	"seq; more than 50 ids is 400 INVALID_QUERY."

// eventLogV2Query is GET /api/v2/events's query: one page of the whole event log, by id.
type eventLogV2Query struct {
	pageQuery
	// After keeps the events above this id, and Before those below it: each an event id, read
	// by integerPositions rather than by the decoder, so one that is no id is the log's own
	// refusal, POSITION_INVALID, naming the field (R5).
	After  *string `query:"after"`
	Before *string `query:"before"`
	// Sort is id, oldest first, or -id, newest first.
	Sort querySort `query:"sort" enum:"id" default:"id"`
	// AsOf is the cut the route answers as of (asOfQuery, asOfGate).
	AsOf string `query:"as_of"`
}

// ownerEventsV2Query is the query of an issue's and a project document's event log: one page of
// it, by seq.
type ownerEventsV2Query struct {
	pageQuery
	// After keeps the events above this seq, and Before those below it.
	After  *string `query:"after"`
	Before *string `query:"before"`
	// IDs keeps these events alone, by event id, at most maxEventIDs of them.
	IDs []int64 `query:"ids,comma" min:"1"`
	// Sort is seq, oldest first, or -seq, newest first.
	Sort querySort `query:"sort" enum:"seq" default:"seq"`
	// AsOf is the cut the routes answer as of (asOfQuery, asOfGate).
	AsOf string `query:"as_of"`
}

// maxEventIDs is the most event ids one read of an owner's log names, as parseEventIDs holds
// /api/v1's to.
const maxEventIDs = 50

// referencesV2Query is GET /api/v2/references's query: the edges of one node.
type referencesV2Query struct {
	pageQuery
	// To reads the backlinks of this dispatch:// reference and From its links; exactly one.
	To   string `query:"to"`
	From string `query:"from"`
	// Kind keeps only these edge kinds.
	Kind []string `query:"kind,comma"`
	// After keeps the mentions above this source_seq, up to the event log's safe horizon, and
	// Before those below it.
	After  *string `query:"after"`
	Before *string `query:"before"`
	// Sort is -created_at, newest first, created_at, source_seq or -source_seq.
	Sort querySort `query:"sort" enum:"created_at,source_seq" default:"-created_at"`
}

// referencesV2 is the body GET /api/v2/references answers: the envelope of the node's edges, each
// as GET /api/v1/references answers it (graphEdgeRead, its excerpt's text_tree for a caller that
// sent Dispatch-Trees: 1), with the node and the kinds this build does not emit beside it.
type referencesV2 struct {
	Node         graphNodeRead `json:"node"`
	UnknownKinds []string      `json:"unknown_kinds,omitempty"`
	page[graphEdgeRead]
}

// myThreadsV2Query is GET /api/v2/me/threads's query.
type myThreadsV2Query struct {
	pageQuery
	// Kind is the kinds of row answered; none is reply alone.
	Kind []string `query:"kind,comma" enum:"reply,agent"`
	// State is unread, inbox or dismissed.
	State string `query:"state" enum:"unread,inbox,dismissed" default:"unread"`
	// After and Before bound a page of the dismissed threads, each the dismissed_at and thread_id
	// of a row: After keeps the rows dismissed after it, oldest dismissal first, and Before the
	// rows dismissed before it, newest dismissal first where no After is given.
	After  *string `query:"after"`
	Before *string `query:"before"`
	// Issue and Artifact narrow the rows to one owner's threads.
	Issue    string `query:"issue"`
	Artifact string `query:"artifact"`
}

// myThreadsV2 is the body GET /api/v2/me/threads answers: the envelope, its total null under
// state=dismissed (logPage), with the snapshot every row was read in beside it.
type myThreadsV2 struct {
	logPage[displaymodel.MyReplyRow]
	AsOf time.Time `json:"as_of"`
}

// logPositions are the after and before one read of a log names, each nil where it names none.
type logPositions struct {
	after, before *int64
}

// integerPositions reads the after and before a request gives a log whose position is an integer
// (R5): each an integer of 0 or more, or 400 POSITION_INVALID naming the parameter and the field.
// An after above the last position the log has written is the same refusal, as there is nothing
// above it to read; last reads that position, and only when an after is given.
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

// knownPosition is a last position integerPositions reads where the caller already holds it.
func knownPosition(last int64) func() (int64, error) {
	return func() (int64, error) { return last, nil }
}

// highestEventID is the highest event id written, the last position of the global event log and
// of the references: max(id), not the safe horizon, so an after the next read will reach is no
// refusal.
func (s *server) highestEventID(ctx context.Context) func() (int64, error) {
	return func() (int64, error) {
		var highest int64
		if err := s.deps.Store.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&highest); err != nil {
			return 0, fmt.Errorf("read the highest event id: %w", err)
		}
		return highest, nil
	}
}

// logOrder is the order one read of a log is answered in: the sort the request names, and where it
// names none, up the log's position field from an after and down it from a before that comes
// alone, and otherwise the route's own default. A before reads down because a page ends at it: a
// before past the end of the log answers its newest page (R5).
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

// sqlDirection is the ORDER BY direction of a sort.
func sqlDirection(sort querySort) string {
	if sort.Descending {
		return "desc"
	}
	return "asc"
}

// listEventLogV2 answers GET /api/v2/events: one page of the global event log by id, capped at the
// safe horizon as GET /api/v1/events/log is (listEventLog), with a null total. At a cut, as that
// route at a cut, the page also ends at the newest event id at the cut (newestEventIDAtTheCut),
// the wait for the horizon runs with no cut, and the page leaves out what the records at the cut
// do not give (eventPageAtTheCut).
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
	through, err := s.sinceHorizon(asof.WithoutCut(r.Context()))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		newest, err := s.newestEventIDAtTheCut(r.Context())
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		through = min(through, newest)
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
	if err := eventPageAtTheCut(r.Context(), events, "/items"); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, logPage[model.Event]{Items: events, Total: nil, Limit: query.Limit, Offset: query.Offset})
}

// ownerEventsRead is one read of an owner's event log, as an /api/v2 request names it.
type ownerEventsRead struct {
	logPositions
	ids  []int64
	sort querySort
	page pageQuery
}

// ownerEventsReadOf reads an owner's log's query: its positions against last, the log's last seq,
// its ids, and its order. A seq is kept in an integer column (events.seq, fitsIntegerColumn), so
// a position past that column's range is no position of any owner's log and is refused as any
// position that is none, 400 POSITION_INVALID, before a query is made with it, where /api/v1's
// lists refuse it 400 INVALID_QUERY (parseEventPosition).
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

// ownerEventsPage is the where, the order, the limit and the offset that choose one page of owner's
// event log, an issue's or a document's, as read names it, over events aliased e, with their
// arguments, and where alone with the arguments it reads, which the page's total counts. The
// owner is the first argument, as $1. readOwnerEventsV2 reads the page by it, and an issue feed's
// validator reads the scopes of the same page by it (issueEventBasis).
func ownerEventsPage(owner owner, read ownerEventsRead) (page, where string, pageArguments, whereArguments []any, err error) {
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
	// The where's arguments are a prefix of the page's: the page appends its own after them, which
	// leaves the prefix as it is, and the capacity cut keeps an append to the where's from writing
	// over the page's.
	whereArguments = arguments[:len(arguments):len(arguments)]
	page = where + ` order by e.seq ` + sqlDirection(read.sort) +
		` limit ` + argument(read.page.Limit) + ` offset ` + argument(read.page.Offset)
	return page, where, arguments, whereArguments, nil
}

// readOwnerEventsV2 reads one page of owner's event log, an issue's or a document's, as read names
// it and who may see it, and the count of every event its filters keep, the page's total. Each
// event of a comment, an ask or a message names the document that post's text resolves against
// for who (model.Event.Scope), and a comment's event quoting its ask's question that ask's
// (model.Event.QuotedAskScope), read by the page's own statement (eventScopeColumns).
func (s *server) readOwnerEventsV2(ctx context.Context, who model.Actor, owner owner, read ownerEventsRead) (page[model.Event], error) {
	selection, where, arguments, counted, err := ownerEventsPage(owner, read)
	if err != nil {
		return page[model.Event]{}, err
	}
	var total int
	if err := s.deps.Store.Pool.QueryRow(ctx, `select count(*) from events e`+where, counted...).Scan(&total); err != nil {
		return page[model.Event]{}, fmt.Errorf("count the owner's events: %w", err)
	}
	arguments = append(arguments, refs.VisibilityArg(who))
	events, err := s.readEventPage(ctx, who, true, eventScopedSelect.at(len(arguments))+selection, arguments...)
	if err != nil {
		return page[model.Event]{}, err
	}
	return newPage(events, total, read.page), nil
}

// eventFeedV2Route names the kept answers of GET /api/v2/issues/{key}/events apart from those of
// /api/v1's feed (eventFeedRoute), whose bodies for the same issue and query differ.
const eventFeedV2Route = http.MethodGet + " /api/v2/issues/{key}/events"

// eventFeedV2ETag is eventFeedETag for the /api/v2 feed for who: the issue, its newest event
// sequence and the query that pages it, read as read names it, with who's credential and the
// scopes of the page's posts (writeReaderScopes), under a line naming the version, so no validator
// one version gave matches the other's answer.
func (s *server) eventFeedV2ETag(who model.Actor, basis eventFeedBasis, read ownerEventsRead, trees bool) string {
	position := func(value *int64) string {
		if value == nil {
			return "none"
		}
		return strconv.FormatInt(*value, 10)
	}
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "version=v2\ncreated=%d\nlast_seq=%d\nafter=%s\nbefore=%s\ndescending=%t\nlimit=%d\noffset=%d\n",
		basis.createdAt.UnixMicro(), basis.lastSeq, position(read.after), position(read.before), read.sort.Descending, read.page.Limit, read.page.Offset)
	for _, id := range read.ids {
		_, _ = fmt.Fprintf(hash, "id=%d\n", id)
	}
	writeReaderScopes(hash, who, basis.scopes)
	return s.listETag(hash, trees)
}

// listIssueEventsV2 answers GET /api/v2/issues/{key}/events: one page of an issue's event log by
// seq, under the ETag and the kept answers GET /api/v1/issues/{key}/events answers under
// (listIssueEvents), keyed apart from that feed's, and like those the caller's own: each event of
// a post names its document for the caller (scopedEvent).
//
// The page a query chooses does not depend on the issue's last seq, which only refuses an after
// above it, so the validator's statement reads the scopes of that page before the seq is known
// (issueEventBasis), and the query is read again against the seq it read, which refuses such an
// after as before. A query that is no page at all reads no scopes, and is refused, after a missing
// issue's 404, as it always was.
//
// At a cut the page is read every time: the issue's sequence at the cut does not move for a post
// deleted after the cut, which the page then reads as deleted, and nothing kept names a cut.
// It leaves out what the records at the cut do not give (eventPageAtTheCut), and goes out under
// an ETag over the cut and the bytes the answer sends, kept under no key (writePastListAnswer).
// The issue's row at the cut gives its sequence then, which an after is held to.
func (s *server) listIssueEventsV2(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	query := v2Query[ownerEventsV2Query](r)
	cut, atCut := asof.CutFrom(r.Context())
	selection, arguments := "", []any{key}
	if !atCut {
		if chosen, err := ownerEventsReadOf(r, query, maxIntegerColumn); err == nil {
			if selection, _, arguments, _, err = ownerEventsPage(issueOwner(key), chosen); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
	}
	basis, err := s.issueEventBasis(r.Context(), selection, arguments)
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
	var kept listAnswerKey
	if !atCut {
		etag := s.eventFeedV2ETag(who, basis, read, trees)
		if answerNotModified(w, r, etag) {
			return
		}
		kept = listAnswerKeyFor(r, eventFeedV2Route, key, etag)
		if s.listAnswers.answer(w, kept) {
			return
		}
	}
	events, err := s.readOwnerEventsV2(r.Context(), s.requestReader(r), issueOwner(key), read)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := eventPageAtTheCut(r.Context(), events.Items, "/items"); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), trees)
	attachEventTrees(events.Items, reader)
	reader.resolve()
	encoded, err := encodeListAnswer(scopedEventPage(events))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if atCut {
		s.writePastListAnswer(w, r, cut, encoded, trees)
		return
	}
	s.writeListAnswer(w, kept, encoded, true)
}

// listArtifactEventsV2 answers GET /api/v2/artifacts/{id}/events: one page of a project document's
// event log by seq, the document held to what GET /api/v1/artifacts/{id}/events holds it to
// (documentOwnerFromRequest), each event of a post naming its document for the caller. At a cut
// the document's row at the cut gives its sequence then, and the page leaves out what the records
// at the cut do not give (eventPageAtTheCut).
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
			// Removed since documentOwnerFromRequest read it, by an earlier build's removal, which
			// kept no row: a document nothing holds.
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
	if err := eventPageAtTheCut(r.Context(), events.Items, "/items"); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	attachEventTrees(events.Items, reader)
	reader.resolve()
	WriteJSON(w, http.StatusOK, scopedEventPage(events))
}

// listReferencesV2 answers GET /api/v2/references: the read GET /api/v1/references makes
// (readReferences), its since read as after, its edges kept below a before, ordered and paged.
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
	edgeQuery.Since = positions.after
	answer, ok := s.readReferences(w, r, actor.Recorded(), edgeQuery, ref, unknownKinds, human)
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

// sortReferenceEdges orders edges, which refs.Edges answers newest first (-created_at), by sort:
// created_at is that order backwards, and source_seq orders by it, an edge with none after every
// edge with one and ties left in the newest-first order.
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

// boolOrder orders false before true.
func boolOrder(left, right bool) int {
	switch {
	case left == right:
		return 0
	case left:
		return 1
	}
	return -1
}

// listMyThreadsV2 answers GET /api/v2/me/threads: the read GET /api/v1/me/replies makes
// (readMyReplies), paged by limit and offset in every state, the dismissed threads between an after
// and a before in place of a cursor, and every state's total counted but the dismissed threads'.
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
	if after != nil {
		if err := s.dismissedAfterWritten(r.Context(), caller, *query.After, after); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	limit := query.Limit
	response, err := s.readMyReplies(r.Context(), caller, myRepliesRead{
		reply: reply, agent: agent, state: query.State,
		limit: &limit, offset: query.Offset, from: from, after: after, issue: issue, artifact: artifact,
		trees: wantsDisplayTrees(r),
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// The dismissed threads are every thread the caller has ever dismissed, read a page at a time
	// from a position, so their total is not counted (null), as the global event log's is not;
	// every other state's is the exact count readMyReplies read.
	answer := myThreadsV2{logPage: logPage[displaymodel.MyReplyRow]{Items: response.Rows, Limit: query.Limit, Offset: query.Offset}, AsOf: response.AsOf}
	if query.State != myRepliesStateDismissed {
		answer.Total = &response.Total
	}
	WriteJSON(w, http.StatusOK, answer)
}

// dismissedThreadPosition reads a position of the dismissed threads, `<RFC3339 time>,<thread id>`,
// that the parameter name gives: the dismissed_at and thread_id of a row, as the answer writes
// them, the id in any spelling uuid.Parse reads, and kept in its canonical spelling, which is the
// one Postgres's uuid reads for every one of them (it refuses urn:uuid:…). One that is not is 400
// POSITION_INVALID naming the parameter and the two fields (R5).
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

// dismissedAfterWritten refuses an after above the last position the caller's dismissed threads
// hold, 400 POSITION_INVALID naming after and the two fields (R5): no thread has been dismissed at
// or after it, so it names no row this log has written.
func (s *server) dismissedAfterWritten(ctx context.Context, caller model.Actor, raw string, after *myRepliesCursor) error {
	var reached bool
	if err := s.deps.Store.Pool.QueryRow(ctx, myDismissedReachesQuery,
		model.CanonicalLogin(caller.ID), after.at, after.thread).Scan(&reached); err != nil {
		return fmt.Errorf("read the newest dismissal of %s: %w", caller.ID, err)
	}
	if !reached {
		return errorf(apicode.PositionInvalid,
			"after is %q, above this log's last %s: no thread has been dismissed at or after it", raw, dismissedPosition.Field)
	}
	return nil
}
