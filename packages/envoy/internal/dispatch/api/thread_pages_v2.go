package api

// thread_pages_v2.go is the three thread logs of an issue on /api/v2 (R5 of
// dispatch://INFRA-4771/spec): GET /api/v2/issues/{key}/comment-threads, /message-threads and
// /ask-threads, the successors of the order=activity pages of GET /api/v1/issues/{key}/comments,
// /messages and /asks. Each selects its threads through the statement its /api/v1 page runs
// (thread_pages.go), so the two versions answer the same threads in the same order, and answers
// {items, total, limit, offset}: the thread with the newest last activity first, and of two with the
// same last activity the one with the larger id first. The position of a thread is its
// last_activity_at and id, `<time>,<id>`, in the form the /api/v1 pages write a before; before keeps
// the threads strictly older than it and after those strictly newer. Each route takes the filters
// its /api/v1 page takes, under the name of its field: person=in and person=none are with_person
// true and false, and none is a thread the project's Legion daemon started, which each member of
// the same name says. No route answers a read at a past time: each is a read of kind asOfNoHistory,
// which asOfGate and refuseLimitedToken refuse as they refuse every such /api/v2 read.

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// threadActivityPosition is the position of a thread log (R5): the time of the thread's newest
// entry, written in threadActivityTime, and the id of its first entry, the id breaking a tie
// between two threads whose last activity is one time. A position is `<time>,<id>` with the id in
// lower case, which threadPosition.cursor writes.
var threadActivityPosition = positionField{Field: "last_activity_at,id", Type: positionTimeAndID}

// threadsV2Query is what the three thread routes take: their page, their positions and the author
// filter. Each route's own query adds its filters.
type threadsV2Query struct {
	pageQuery
	// After keeps the threads above this position, and Before those below it: each
	// `<last_activity_at>,<id>`, read by readThreadPosition rather than by the decoder, so one that
	// is no position is the log's own refusal, POSITION_INVALID, naming the field (R5).
	After  *string `query:"after"`
	Before *string `query:"before"`
	// Author keeps the threads that hold an entry this actor wrote: a person's login, or a session id.
	Author *string `query:"author"`
}

// commentThreadsV2Query is GET /api/v2/issues/{key}/comment-threads's query.
type commentThreadsV2Query struct {
	threadsV2Query
	// Artifact keeps the threads whose first comment is anchored in this document of the issue.
	Artifact string `query:"artifact"`
	// WithPerson keeps the threads with a person in them (true) or with none (false).
	WithPerson *bool `query:"with_person"`
}

// messageThreadsV2Query is GET /api/v2/issues/{key}/message-threads's query.
type messageThreadsV2Query struct {
	threadsV2Query
	// WithPerson keeps the threads with a person in them (true), the threads with none (false), or
	// the threads the issue's Legion daemon started (none).
	WithPerson queryFilter[bool] `query:"with_person"`
}

// askThreadsV2Query is GET /api/v2/issues/{key}/ask-threads's query.
type askThreadsV2Query struct {
	threadsV2Query
	// State keeps the open asks, the answered ones or every ask of the issue.
	State string `query:"state" enum:"all,open,answered" default:"all"`
	// Include adds thread, which carries each ask's thread, as GET /api/v2/issues/{key}/asks does.
	Include []string `query:"include,comma" enum:"thread"`
}

// commentThreadV2 is one item of GET /api/v2/issues/{key}/comment-threads: the thread's first
// comment, its own fields at top level, and its replies, as GET /api/v2/comments/{id} answers
// them (commentReadV2 without its blocks), with the time of the thread's newest entry and whether
// a person is in the thread.
type commentThreadV2 struct {
	commentV2
	Replies []commentV2 `json:"replies"`
	// LastActivityAt is written in threadActivityTime, the form a position takes back.
	LastActivityAt string `json:"last_activity_at"`
	// WithPerson is true where a user wrote an entry of the thread, its root is anchored or one of its
	// replies stores a quote, and false otherwise.
	WithPerson bool `json:"with_person"`
}

// messageThreadItemV2 is one item of GET /api/v2/issues/{key}/message-threads: the thread as GET
// /api/v2/messages/{id} answers it, with the time of its newest entry and its with_person.
type messageThreadItemV2 struct {
	messageThreadV2
	// LastActivityAt is written in threadActivityTime, the form a position takes back.
	LastActivityAt string `json:"last_activity_at"`
	// WithPerson is true where a user wrote an entry of the thread or its root names no target, false
	// where its root targets a role or a session and no user wrote an entry, and null for a thread the
	// issue's Legion daemon started, which the filter spells none (R1.6).
	WithPerson *bool `json:"with_person"`
}

// askThreadItemV2 is one item of GET /api/v2/issues/{key}/ask-threads: the ask as GET
// /api/v2/issues/{key}/asks answers it, its thread with include=thread, and the time of the thread's
// newest entry.
type askThreadItemV2 struct {
	askV2
	// LastActivityAt is written in threadActivityTime, the form a position takes back.
	LastActivityAt string `json:"last_activity_at"`
}

// readThreadPosition reads the position the query names for name, nil where it names none, or 400
// POSITION_INVALID naming the parameter and the position's two fields: the one form the /api/v1
// pages write (parseThreadPosition).
func readThreadPosition(name string, raw *string) (*threadPosition, error) {
	if raw == nil {
		return nil, nil
	}
	position, ok := parseThreadPosition(*raw)
	if !ok {
		return nil, errorf(apicode.PositionInvalid,
			"%s reads the %s of a thread, a UTC time with six fractional digits and Z, a comma and a lower-case id, as an item of the page writes them; %q is none",
			name, threadActivityPosition.Field, *raw)
	}
	return &position, nil
}

// page is the threadPage the query names, with the with_person it keeps (empty for every thread):
// its positions read as above, and an author that is empty refused, as the /api/v1 pages refuse it,
// where it would silently keep every thread.
func (query threadsV2Query) page(withPerson string) (threadPage, error) {
	page := threadPage{limit: query.Limit, offset: query.Offset, withPerson: withPerson}
	var err error
	if page.before, err = readThreadPosition("before", query.Before); err != nil {
		return threadPage{}, err
	}
	if page.after, err = readThreadPosition("after", query.After); err != nil {
		return threadPage{}, err
	}
	if query.Author != nil {
		if *query.Author == "" {
			return threadPage{}, errorf(apicode.InvalidQuery, "author must be %s", threadPageFixedValues["author"])
		}
		page.author = *query.Author
	}
	return page, nil
}

// canonical writes the parameters every thread route shares as the page the request named reads
// them, one a line, so a request that names a parameter at its default and one that leaves it out
// hash alike, and two that differ in any parameter hash apart.
func (p threadPage) canonical() string {
	cursor := func(position *threadPosition) string {
		if position == nil {
			return ""
		}
		return position.cursor()
	}
	return fmt.Sprintf("limit=%d\noffset=%d\nbefore=%q\nafter=%q\nauthor=%q\nwith_person=%q\n",
		p.limit, p.offset, cursor(p.before), cursor(p.after), p.author, p.withPerson)
}

// requireAfterWritten refuses an after above the newest thread of the issue on the route, 400
// POSITION_INVALID naming after and the position's fields (R5): no thread stands at or above it, so
// it names no position the route wrote. The newest thread is of the whole route, with no filter
// applied (newest is a page of one thread read with none), and not of the threads the request's
// filters keep: a thread's last activity only grows and a thread never leaves the route's threads
// (a deleted entry still counts), so no position the route wrote is above it, where a filter can
// drop a thread the route wrote a position for (an ask answered under state=open, a reply of a
// person's under with_person=false). selected is the page the request read: a thread it keeps
// stands above after, so the route's newest thread does too, and newest is read only where the
// page kept none.
func requireAfterWritten(after *threadPosition, selected selectedThreads, newest func() (selectedThreads, error)) error {
	if after == nil || selected.total > 0 {
		return nil
	}
	route, err := newest()
	if err != nil {
		return fmt.Errorf("read the newest thread of the issue: %w", err)
	}
	if len(route.positions) == 0 || after.newerThan(route.positions[0]) {
		return errorf(apicode.PositionInvalid,
			"after is %q, above this log's last %s: no thread of the issue stands at or above it", after.cursor(), threadActivityPosition.Field)
	}
	return nil
}

// refuseThreadPage writes the refusal of a page that answerNotModified has already put its ETag on,
// with no validator on it: the ETag of a page the request goes on to refuse validates nothing.
func (s *server) refuseThreadPage(w http.ResponseWriter, r *http.Request, err error) {
	w.Header().Del("ETag")
	s.writeHandlerError(w, r, err)
}

// withPersonValue is the with_person a filter that may name none keeps, as the statements spell it:
// empty where the query names none.
func withPersonValue(filter queryFilter[bool]) string {
	switch {
	case !filter.Set:
		return ""
	case filter.None:
		return queryNone
	}
	return strconv.FormatBool(filter.Value)
}

// withPersonMember is the with_person member of a message thread the statement spelled person:
// true, false, or null for none.
func withPersonMember(person string) *bool {
	if person == queryNone {
		return nil
	}
	return new(person == "true")
}

// commentThreadsV2ETag is the validator of one page of an issue's comment threads: the issue, its
// created_at (so an issue key recycled across resets never shares a validator with the issue that
// held it before), the comment list's watermark and the issue's event sequence, which move for
// every write a page shows (commentListETag), and every parameter of the request, under lines
// naming the version and the route, so no validator of another route or version matches this one.
func (s *server) commentThreadsV2ETag(key, artifact string, basis commentListBasis, page threadPage, trees bool) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "version=v2\nroute=%s\nissue=%s\ncreated=%d\nwatermark=%d\nlast_seq=%d\nartifact=%q\n%s",
		commentThreadsV2Name, key, basis.createdAt.UnixMicro(), basis.watermark, basis.lastSeq, artifact, page.canonical())
	return s.listETag(hash, trees)
}

// listIssueCommentThreadsV2 answers GET /api/v2/issues/{key}/comment-threads: one page of the
// threads GET /api/v1/issues/{key}/comments?order=activity answers (selectCommentThreads,
// commentThreadRows), under a validator read first, in one statement over metadata, as the comment
// list's is (listIssueCommentsV2): a reader that holds it, or a request this server kept the answer
// of, builds no thread. The answer is read as everyReader, as /api/v1's page is, so what is kept
// holds no reply block reserved for one caller.
func (s *server) listIssueCommentThreadsV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	query := v2Query[commentThreadsV2Query](r)
	withPerson := ""
	if query.WithPerson != nil {
		withPerson = strconv.FormatBool(*query.WithPerson)
	}
	page, err := query.page(withPerson)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	artifact := strings.TrimSpace(query.Artifact)
	basis, err := s.readCommentListBasis(r.Context(), issueOwner(key))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !basis.ownerHeld {
		s.writeHandlerError(w, r, errorf(apicode.IssueNotFound, "no issue %s", key))
		return
	}
	trees := wantsDisplayTrees(r)
	etag := s.commentThreadsV2ETag(key, artifact, basis, page, trees)
	if answerNotModified(w, r, etag) {
		return
	}
	kept := listAnswerKeyFor(r, commentThreadsV2Route, key, etag)
	if s.listAnswers.answer(w, kept) {
		return
	}
	selected, err := s.selectCommentThreads(r.Context(), key, artifact, page)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := requireAfterWritten(page.after, selected, func() (selectedThreads, error) {
		return s.selectCommentThreads(r.Context(), key, "", threadPage{limit: 1})
	}); err != nil {
		s.refuseThreadPage(w, r, err)
		return
	}
	rows, err := s.commentThreadRows(r.Context(), key, selected, trees)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	items := make([]commentThreadV2, len(rows))
	for index, row := range rows {
		items[index] = commentThreadV2{
			commentV2: newCommentV2(row.Comment), Replies: newCommentsV2(row.Replies),
			LastActivityAt: row.LastActivityAt, WithPerson: selected.people[index] == "true",
		}
	}
	encoded, err := encodeListAnswer(newPage(items, selected.total, pageQuery{Limit: page.limit, Offset: page.offset}))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeListAnswer(w, kept, encoded, basis.ownerHeld)
}

// writeThreadAnswerV2 answers one page of message threads or ask threads: encoded, under a
// validator over its own bytes and the parameters of the request (canonical), which the bytes alone
// would not say (two filters that keep the same threads answer one body), as an issue's references
// are answered (issueReferencesV2ETag). A reader that holds it is answered 304. Neither page has a
// validator of metadata to read first, since a message's and an ask's page moves with writes
// no counter of theirs counts, so the page is built to be hashed.
func (s *server) writeThreadAnswerV2(w http.ResponseWriter, r *http.Request, route, canonical string, answer any) {
	encoded, err := encodeListAnswer(answer)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "version=v2\nroute=%s\n%s", route, canonical)
	_, _ = hash.Write(encoded)
	if answerNotModified(w, r, s.listETag(hash, wantsDisplayTrees(r))) {
		return
	}
	writeListAnswerBytes(w, false, encoded)
}

// commentThreadsV2Name, messageThreadsV2Route and askThreadsV2Route name the routes whose
// validators commentThreadsV2ETag and writeThreadAnswerV2 hash, so no validator of one route is
// another's.
const (
	commentThreadsV2Name  = "comment-threads"
	messageThreadsV2Route = "message-threads"
	askThreadsV2Route     = "ask-threads"
)

// listIssueMessageThreadsV2 answers GET /api/v2/issues/{key}/message-threads: one page of the
// threads GET /api/v1/issues/{key}/messages?order=activity answers (selectMessageThreads,
// messageThreadRows), each as GET /api/v2/messages/{id} answers its conversation, read as the
// request's reader.
func (s *server) listIssueMessageThreadsV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	query := v2Query[messageThreadsV2Query](r)
	page, err := query.page(withPersonValue(query.WithPerson))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !s.requireIssueV2(w, r, key) {
		return
	}
	selected, err := s.selectMessageThreads(r.Context(), key, page)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := requireAfterWritten(page.after, selected, func() (selectedThreads, error) {
		return s.selectMessageThreads(r.Context(), key, threadPage{limit: 1})
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	rows, err := s.messageThreadRows(r.Context(), s.requestReader(r), selected, wantsDisplayTrees(r))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	items := make([]messageThreadItemV2, len(rows))
	for index, row := range rows {
		items[index] = messageThreadItemV2{
			messageThreadV2: messageThreadOf(row.messageRead), LastActivityAt: row.LastActivityAt,
			WithPerson: withPersonMember(selected.people[index]),
		}
	}
	s.writeThreadAnswerV2(w, r, messageThreadsV2Route, page.canonical(),
		newPage(items, selected.total, pageQuery{Limit: page.limit, Offset: page.offset}))
}

// askThreadItemsV2 are the asks of selected, in its order, each as GET /api/v2/issues/{key}/asks
// reads it (askV2Rows, completeAsksV2), its thread with thread, and no mark.
func (s *server) askThreadItemsV2(ctx context.Context, r *http.Request, selected selectedThreads, thread bool) ([]askThreadItemV2, error) {
	if len(selected.positions) == 0 {
		return []askThreadItemV2{}, nil
	}
	read := askV2Read{}
	ids := read.argument(selected.ids())
	read.where("a.id = any(" + ids + "::uuid[])")
	read.order = "array_position(" + ids + "::uuid[], a.id)"
	rows, err := s.askV2Rows(ctx, s.deps.Store.Pool, read, nil)
	if err != nil {
		return nil, err
	}
	if err := s.completeAsksV2(ctx, r, rows, thread, false); err != nil {
		return nil, err
	}
	at := make(map[string]string, len(selected.positions))
	for _, position := range selected.positions {
		at[position.id] = position.activity()
	}
	items := make([]askThreadItemV2, len(rows))
	for index := range rows {
		items[index] = askThreadItemV2{askV2: rows[index], LastActivityAt: at[rows[index].ID]}
	}
	return items, nil
}

// listIssueAskThreadsV2 answers GET /api/v2/issues/{key}/ask-threads: one page of the asks GET
// /api/v1/issues/{key}/asks?order=activity answers, of the state the query names
// (selectAskThreads), each as GET /api/v2/issues/{key}/asks answers it, resolved_priority and
// priority_from among its members and opened_event_id, and with its thread under include=thread.
func (s *server) listIssueAskThreadsV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	query := v2Query[askThreadsV2Query](r)
	page, err := query.page("")
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !s.requireIssueV2(w, r, key) {
		return
	}
	selected, err := s.selectAskThreads(r.Context(), key, query.State, page)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := requireAfterWritten(page.after, selected, func() (selectedThreads, error) {
		return s.selectAskThreads(r.Context(), key, "all", threadPage{limit: 1})
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	thread := slices.Contains(query.Include, "thread")
	items, err := s.askThreadItemsV2(r.Context(), r, selected, thread)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeThreadAnswerV2(w, r, askThreadsV2Route, fmt.Sprintf("%sstate=%q\nthread=%t\n", page.canonical(), query.State, thread),
		newPage(items, selected.total, pageQuery{Limit: page.limit, Offset: page.offset}))
}

// threadLogDescription is what each of the three thread routes says of its log: what, the route
// and the /api/v1 page it succeeds; entries, what its thread and its item are; filters, its own
// filters; and validator, what its ETag hashes. It is one definition, as threadPageDescription is
// for the /api/v1 pages, so the three rows state one rule.
func threadLogDescription(what, entries, filters, validator string) string {
	return fmt.Sprintf("%[1]s %[2]s Each item is a thread, with last_activity_at, the newest time an entry of the thread was written, "+
		"cut to whole microseconds and written in UTC with six fractional digits, such as 2026-11-23T22:34:52.010780Z: a deleted entry counts and an edit does not. "+
		"The threads come newest last activity first, and of two with the same last activity the one with the larger id first. "+
		"Position: last_activity_at,id, each bound <last_activity_at>,<id>, the two members of an item a page answered, written as the item writes them, the id in lower case. "+
		"before keeps the threads strictly older than the position and after those strictly newer, both together a window. "+
		"limit 1 to %[3]d (default %[4]d) and offset, which skips threads once the filters and the positions have kept theirs; {items, total, limit, offset}, total the exact count of the threads the filters and the positions keep. "+
		"author=<login or session id> keeps the threads that hold an entry that actor wrote: a person's login, matched with no regard to case, or a session id, matched exactly; an empty author is 400 INVALID_QUERY. "+
		"%[5]s %[6]s "+
		"A before or an after that is no position of the route, and an after above the newest thread of the issue on the route, whatever the filters keep, are 400 POSITION_INVALID naming the parameter and last_activity_at,id. "+
		"404 ISSUE_NOT_FOUND for an issue that does not exist.",
		what, entries, contracts.MaxThreadPageLimit, contracts.DefaultThreadPageLimit, filters, validator)
}
