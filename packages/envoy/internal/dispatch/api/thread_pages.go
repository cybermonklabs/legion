package api

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// threadActivityTime is the UTC layout for both last_activity_at and the time in before.
// Its six fixed fractional digits match the precision of the database sort key. The page
// statements cut times to microseconds, never round them, so a cursor marks the same position
// the reader saw.
const threadActivityTime = "2006-01-02T15:04:05.000000Z"

// threadPage is the position, size and filters of an issue's activity page, as parsed by
// parseThreadPage for /api/v1 and as the /api/v2 thread routes read theirs (thread_pages_v2.go).
// An absent position means the first page, and empty filters narrow nothing.
type threadPage struct {
	limit  int
	before *threadPosition
	author string
	// person is /api/v1's filter, in or none. A /api/v2 page names withPerson instead.
	person string
	// after, offset and withPerson are /api/v2's, which parseThreadPage leaves at their zero
	// values: an /api/v1 page keeps no thread out for lying at or below an after, and skips none.
	after      *threadPosition
	offset     int
	withPerson string
}

// personFilter is the with_person value the page keeps: true, false or none as a thread's with_person
// says it, and empty for every thread. /api/v1's in keeps the threads that say true and its none
// those that say false.
func (p threadPage) personFilter() string {
	switch {
	case p.withPerson != "":
		return p.withPerson
	case p.person == "in":
		return "true"
	case p.person == "none":
		return "false"
	}
	return ""
}

// threadPosition is the sort key of one thread: its newest entry's time and its root's UUID.
// The UUID breaks ties so that a later page can start strictly below the previous page.
type threadPosition struct {
	at time.Time
	id string
}

// activity formats the time the page row and its cursor share.
func (p threadPosition) activity() string { return p.at.UTC().Format(threadActivityTime) }

// cursor writes before in the canonical form parseThreadPage accepts. The comment validator
// hashes this same form so a cached answer belongs to the position it was read from.
func (p threadPosition) cursor() string { return p.activity() + "," + p.id }

// newerThan reports whether p stands above other: its time is later, or the same and its UUID is
// larger. A UUID in lower case orders as PostgreSQL orders it.
func (p threadPosition) newerThan(other threadPosition) bool {
	return p.at.After(other.at) || (p.at.Equal(other.at) && p.id > other.id)
}

// parseThreadPosition reads a position in the one form the pages write (cursor): the time of a
// thread's newest entry, a comma and its lower-case UUID. Any other text, a time in another
// precision or zone and an upper-case UUID included, names no position a page wrote.
func parseThreadPosition(raw string) (threadPosition, bool) {
	at, id, _ := strings.Cut(raw, ",")
	stamp, timeErr := time.Parse(threadActivityTime, at)
	parsed, idErr := uuid.Parse(id)
	position := threadPosition{at: stamp, id: parsed.String()}
	return position, timeErr == nil && idErr == nil && position.cursor() == raw
}

// parseThreadPage reads the query shared by the three issue thread lists. Without order or
// any page parameter, nil leaves the existing list unchanged. Page parameters require
// order=activity because the list's oldest-first order has no activity cursor. The page
// refuses other orders because its cursor has meaning only in activity order.
//
// A repeated key does not name one value. A non-integer or out-of-range limit does not name
// a supported size. A before that cannot round-trip as a UTC time and lower-case UUID does
// not mark a position this API wrote. An empty author must not silently disable the filter.
// Each caller supplies its allowed person values, so a route never ignores an unsupported one.
func parseThreadPage(query url.Values, people ...string) (*threadPage, error) {
	invalid := func(key string) error {
		return errorf(apicode.InvalidQuery, "%s must be %s", key, threadPageValues(key, people))
	}
	for _, key := range []string{"order", "limit", "before", "author", "person"} {
		if len(query[key]) > 1 {
			return nil, invalid(key)
		}
	}
	if !query.Has("order") {
		for _, key := range []string{"limit", "before", "author", "person"} {
			if !query.Has(key) {
				continue
			}
			if key == "person" && len(people) == 0 {
				return nil, invalid(key)
			}
			return nil, errorf(apicode.InvalidQuery, "%s must be absent without order=activity; with it, %s", key, threadPageValues(key, people))
		}
		return nil, nil
	}
	if query.Get("order") != "activity" {
		return nil, invalid("order")
	}
	p := &threadPage{limit: contracts.DefaultThreadPageLimit, author: query.Get("author"), person: query.Get("person")}
	if limit, present, valid := parseQueryInt(query, "limit", 1, contracts.MaxThreadPageLimit); present {
		if !valid {
			return nil, invalid("limit")
		}
		p.limit = limit
	}
	if query.Has("before") {
		position, ok := parseThreadPosition(query.Get("before"))
		if !ok {
			return nil, invalid("before")
		}
		p.before = &position
	}
	if query.Has("author") && p.author == "" {
		return nil, invalid("author")
	}
	if query.Has("person") && !slices.Contains(people, p.person) {
		return nil, invalid("person")
	}
	return p, nil
}

// threadPageFixedValues are the values each page parameter but person takes, as a refusal
// names them. They are the same on every route, so they are written once.
var threadPageFixedValues = map[string]string{
	"order":  "activity",
	"limit":  fmt.Sprintf("one integer from 1 to %d", contracts.MaxThreadPageLimit),
	"before": "one position: a UTC timestamp with six fractional digits and Z, a comma, and a lower-case UUID",
	"author": "one non-empty login or session ID",
}

// threadPageValues is the values key takes on a route whose person filter takes people, as a
// refusal of key names them. Only a refusal calls it, so an answered page builds no text.
func threadPageValues(key string, people []string) string {
	if key != "person" {
		return threadPageFixedValues[key]
	}
	if len(people) == 0 {
		return "absent (this route does not take a person filter)"
	}
	return "one value: " + strings.Join(people, " or ")
}

// selectThreadPage is the final select shared by the three page statements. It keeps the threads
// strictly below before and strictly above after, then answers the page those leave, newest
// activity and largest UUID first, from offset: each with its with_person, which a route that has
// none answers null, and the count of every thread the filters and the two positions keep. A page
// that holds no thread still answers one row, of that count alone, so total is exact for an offset
// past the last thread and a before below the first.
const selectThreadPage = `
 , bounded as (
  select id, last_activity_at, with_person from threads
  where ($3::timestamptz is null or (last_activity_at, id) < ($3, $4::uuid))
   and ($6::timestamptz is null or (last_activity_at, id) > ($6, $7::uuid))
 )
 select page.id::text, page.last_activity_at, page.with_person, kept.total
 from (select count(*) as total from bounded) kept
 left join lateral (
  select id, last_activity_at, with_person from bounded
  order by last_activity_at desc, id desc
  limit $5 offset $8
 ) page on true`

// args binds the common parameters in the order the page statements expect, which each statement's
// own begin after: $9. A null position disables its filter.
func (p threadPage) args(key string) []any {
	var before, beforeID, after, afterID any
	if p.before != nil {
		before, beforeID = p.before.at, p.before.id
	}
	if p.after != nil {
		after, afterID = p.after.at, p.after.id
	}
	return []any{key, p.author, before, beforeID, p.limit, after, afterID, p.offset}
}

// selectedThreads is the ordered result of one page statement. The three page readers use
// ids to batch their follow-up reads and positions to keep the selected activity times.
type selectedThreads struct {
	positions []threadPosition
	// people is the with_person of each position, in the same order: true, false or none, and empty
	// on a route that has none.
	people []string
	before *string
	// remaining is what follows the page, and total the count of the threads the filters and the
	// positions select, whatever the page's limit and offset.
	remaining int
	total     int
}

// ids are the selected threads' ids in page order, read from positions.
func (s selectedThreads) ids() []string {
	ids := make([]string, len(s.positions))
	for i, pos := range s.positions {
		ids[i] = pos.id
	}
	return ids
}

// selectThreads reads the page's positions and subtracts the selected rows from the count of the
// threads the statement keeps. It gives the last row's cursor only when another row follows. A full
// page can still be the last one, so its length alone does not determine whether it has a cursor.
func selectThreads(ctx context.Context, q queryer, statement string, args ...any) (selectedThreads, error) {
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return selectedThreads{}, err
	}
	defer rows.Close()
	var result selectedThreads
	for rows.Next() {
		var id, with *string
		var at *time.Time
		if err := rows.Scan(&id, &at, &with, &result.total); err != nil {
			return selectedThreads{}, err
		}
		// The row of a page with no thread names none.
		if id == nil {
			continue
		}
		result.positions = append(result.positions, threadPosition{at: *at, id: *id})
		result.people = append(result.people, deref(with))
	}
	if err := rows.Err(); err != nil {
		return selectedThreads{}, err
	}
	result.remaining = result.total - len(result.positions)
	// A page of an offset past the last thread holds no thread to take a cursor from.
	if result.remaining > 0 && len(result.positions) > 0 {
		result.before = new(result.positions[len(result.positions)-1].cursor())
	}
	return result, nil
}

// threadAuthorMatches is the predicate all three page statements use for an entry's actor.
// User logins match without regard to case, as they do in user_threads. Session IDs match
// exactly, even if one happens to spell a person's login.
func threadAuthorMatches(actor string) string {
	return fmt.Sprintf(`(case %[1]s->>'kind'
  when 'user' then user_threads_login(%[1]s->>'id') = user_threads_login($2)
  when 'session' then %[1]s->>'id' = $2
  else false end)`, actor)
}

// commentThreadRow groups the root and replies from the existing flat list, shaped as that
// list shapes them and with replies oldest first, in commentRead's members. It adds
// last_activity_at for the thread.
type commentThreadRow struct {
	commentRead
	LastActivityAt string `json:"last_activity_at"`
}

// commentThreadPage is the issue comment route's activity answer. Its before and remaining
// refer to threads, not the individual comments and replies.
type commentThreadPage struct {
	Threads   []commentThreadRow `json:"threads"`
	Before    *string            `json:"before"`
	Remaining int                `json:"remaining"`
}

// commentPersonTerms is what puts a person in a comment thread, read over the thread's comments: a
// user's entry, an anchored root or a stored reply quote. The stored quote keeps the thread on text
// even when the reply's read hides the deleted parent's words.
const commentPersonTerms = `author->>'kind' = 'user' or (reply_to is null and anchor is not null) or replies_to_quote is not null`

// commentThreadPageQuery selects a page of root IDs for readCommentThreadPage. Writers
// flatten reply_to to the root, so grouping needs no walk. Ask comments belong to their ask,
// and a group without its own root is not a comment thread.
//
// Creation times decide activity, including deleted entries but not edits. The author filter
// can match any entry, but artifact matches the root's anchor so replies stay in the thread.
// A thread's with_person is true where a comment meets commentPersonTerms, and false otherwise;
// $10 is the value the page keeps, or empty for every thread, so /api/v1's person=in and a
// /api/v2 with_person=true select by one definition. $9 is the artifact, and $1 to $8 are
// threadPage.args.
var commentThreadPageQuery = `
 with grouped as (
  select coalesce(reply_to, id) as id, max(created_at) as last_activity_at,
   case when bool_or(` + commentPersonTerms + `) then 'true' else 'false' end as with_person
  from comments
  where issue_key = $1 and ask_id is null
  group by coalesce(reply_to, id)
  having bool_or(reply_to is null)
   and ($2 = '' or bool_or(` + threadAuthorMatches("author") + `))
   and ($9 = '' or bool_or(reply_to is null and anchor->>'artifact_id' = $9))
 ), threads as (
  select id, last_activity_at, with_person from grouped
  where $10 = '' or with_person = $10
 )` + selectThreadPage

// selectCommentThreads reads the positions of the page commentThreadPageQuery selects.
func (s *server) selectCommentThreads(ctx context.Context, key, artifact string, page threadPage) (selectedThreads, error) {
	return selectThreads(ctx, s.deps.Store.Pool, commentThreadPageQuery, append(page.args(key), artifact, page.personFilter())...)
}

// readCommentThreadPage builds only the threads selected by commentThreadPageQuery. Like the
// kept list in answerCommentList, it reads as everyReader so a cached answer cannot expose
// a reply block reserved for one caller.
func (s *server) readCommentThreadPage(ctx context.Context, key, artifact string, page threadPage, trees bool) (commentThreadPage, error) {
	selected, err := s.selectCommentThreads(ctx, key, artifact, page)
	if err != nil {
		return commentThreadPage{}, err
	}
	threads, err := s.commentThreadRows(ctx, key, selected, trees)
	if err != nil {
		return commentThreadPage{}, err
	}
	return commentThreadPage{Threads: threads, Before: selected.before, Remaining: selected.remaining}, nil
}

// commentThreadRows are the threads of selected, in its order, each as readCommentThreadPage
// shapes it.
func (s *server) commentThreadRows(ctx context.Context, key string, selected selectedThreads, trees bool) ([]commentThreadRow, error) {
	pool := s.deps.Store.Pool
	threads := make([]commentThreadRow, len(selected.positions))
	if len(selected.positions) == 0 {
		return threads, nil
	}
	rows, err := pool.Query(ctx, `select `+commentColumns+`
  from comments where (id = any($1::uuid[]) or reply_to = any($1::uuid[]))
   and issue_key = $2 and ask_id is null
  order by created_at, id`, selected.ids(), key)
	if err != nil {
		return nil, err
	}
	comments, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Comment, error) { return scanComment(row) })
	if err != nil {
		return nil, err
	}
	comments, err = s.hydrateCommentSideTables(ctx, pool, everyReader, comments)
	if err != nil {
		return nil, err
	}
	indexes := make(map[string]int, len(selected.positions))
	for i, pos := range selected.positions {
		indexes[pos.id] = i
		threads[i] = commentThreadRow{commentRead: commentRead{Replies: []shapedComment{}}, LastActivityAt: pos.activity()}
	}
	reader := s.readDisplayTrees(ctx, trees)
	reads := shapedComments(comments, reader)
	// Resolve the trees before copying shaped comments into their threads.
	reader.resolve()
	for _, read := range reads {
		if read.ReplyTo == nil {
			threads[indexes[read.ID]].Comment = read
		} else {
			thread := &threads[indexes[*read.ReplyTo]]
			thread.Replies = append(thread.Replies, read)
		}
	}
	return threads, nil
}

// messageThreadRow is the existing issue message list row with last_activity_at added.
type messageThreadRow struct {
	messageRead
	LastActivityAt string `json:"last_activity_at"`
}

// messageThreadPage is what listIssueMessages answers for order=activity. Its cursor and
// count refer to the filtered roots, not their replies.
type messageThreadPage struct {
	Threads   []messageThreadRow `json:"threads"`
	Before    *string            `json:"before"`
	Remaining int                `json:"remaining"`
}

// messageThreadPageQuery selects roots and their activity for readMessageThreadPage. A
// thread includes replies at every depth. Any entry can match author or supply a person's
// participation. Creation times decide activity, including deleted entries but not edits.
//
// A thread's with_person is none where the issue project's daemon wrote its root, even when a
// person wrote the rest. Of every other thread it is true where a user wrote an entry or the root
// names no target, and false where the root targets a role or session and no entry is by a user.
// $9 is the value the page keeps, or empty for every thread, so /api/v1's person=in and
// person=none and a /api/v2 with_person select by one definition: the daemon's roots are kept out
// of the walk's seed under true and false, so even a person's reply cannot bring them back, and
// they alone are in it under none. Without a value, the daemon is an ordinary author. $10 is the
// daemon's session, and $1 to $8 are threadPage.args.
var messageThreadPageQuery = `
 with recursive roots as (
  select id, author, created_at, target,
   author->>'kind' = 'session' and author->>'id' = $10 as daemon
  from messages
  where issue_key = $1 and in_reply_to is null
   and ($9 = '' or ($9 = 'none') = (author->>'kind' = 'session' and author->>'id' = $10))
 ), entries as (
  select id as root_id, id, author, created_at from roots
  union all
  select e.root_id, m.id, m.author, m.created_at
  from entries e join messages m on m.in_reply_to = e.id
 ), activity as (
  select root_id as id, max(created_at) as last_activity_at, bool_or(author->>'kind' = 'user') as has_person
  from entries group by root_id
  having $2 = '' or bool_or(` + threadAuthorMatches("author") + `)
 ), people as (
  select a.id, a.last_activity_at,
   case when r.daemon then 'none'
    when a.has_person or r.target is null then 'true'
    else 'false' end as with_person
  from activity a join roots r on r.id = a.id
 ), threads as (
  select id, last_activity_at, with_person from people
  where $9 = '' or with_person = $9
 )` + selectThreadPage

// selectMessageThreads reads the positions of the page messageThreadPageQuery selects.
func (s *server) selectMessageThreads(ctx context.Context, key string, page threadPage) (selectedThreads, error) {
	return selectThreads(ctx, s.deps.Store.Pool, messageThreadPageQuery, append(page.args(key), page.personFilter(), legionDaemonSessionOf(key))...)
}

// readMessageThreadPage selects roots first, then uses hydrateMessageThreads as the list
// does. This limits body and display tree work to the chosen threads.
func (s *server) readMessageThreadPage(ctx context.Context, who model.Actor, key string, page threadPage, trees bool) (messageThreadPage, error) {
	selected, err := s.selectMessageThreads(ctx, key, page)
	if err != nil {
		return messageThreadPage{}, err
	}
	threads, err := s.messageThreadRows(ctx, who, selected, trees)
	if err != nil {
		return messageThreadPage{}, err
	}
	return messageThreadPage{Threads: threads, Before: selected.before, Remaining: selected.remaining}, nil
}

// messageThreadRows are the threads of selected, in its order, each as readMessageThreadPage
// shapes it for who.
func (s *server) messageThreadRows(ctx context.Context, who model.Actor, selected selectedThreads, trees bool) ([]messageThreadRow, error) {
	threads := make([]messageThreadRow, 0, len(selected.positions))
	if len(selected.positions) == 0 {
		return threads, nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `select `+messageColumns+`
  from unnest($1::uuid[]) with ordinality picked(thread_id, pos)
  join messages on id = picked.thread_id order by picked.pos`, selected.ids())
	if err != nil {
		return nil, err
	}
	roots, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Message, error) { return scanMessage(row) })
	if err != nil {
		return nil, err
	}
	reads, err := s.hydrateMessageThreads(ctx, who, roots, trees)
	if err != nil {
		return nil, err
	}
	for i, read := range reads {
		threads = append(threads, messageThreadRow{messageRead: read, LastActivityAt: selected.positions[i].activity()})
	}
	return threads, nil
}

// askThreadRow is the existing issue ask list row, including thread when requested, with
// last_activity_at added.
type askThreadRow struct {
	issueAskRow
	LastActivityAt string `json:"last_activity_at"`
}

// askThreadPage is what listIssueAsks answers for order=activity. Its cursor and remaining
// count refer to asks matching the filters.
type askThreadPage struct {
	Threads   []askThreadRow `json:"threads"`
	Before    *string        `json:"before"`
	Remaining int            `json:"remaining"`
}

// askThreadPageQueryAll, askThreadPageQueryOpen and askThreadPageQueryAnswered select asks for
// readAskThreadPage, one statement per state. The ask, its ask_id comments, its current answer
// and its current resolution are the thread's entries. Each can match the author and decide
// the newest activity. The answer names a login and the resolution names an actor. Replaced
// answers and resolutions count for neither filter nor sort.
//
// The state, the answer and the resolution are the ones the ask's node holds, as the list reads
// them (asks.NodeStateOf, asks.NodeAnsweredAtTextOf, asks.NodeAnswererOf,
// asks.NodeResolutionOf): every read of an answer reads the node (R3). The state is written in as
// a literal, one statement per state, as the list's are (listIssueAsksQueryOpen); no index of asks
// holds the node's state, so the page reaches the issue's asks through asks_issue_key and filters
// each by its node. The answer and resolution times are cut as text before the timestamptz cast,
// which would otherwise round them and move the cursor away from the entry's time at microsecond
// precision.
//
// askThreadRowsQuery reads the selected asks as the list reads them, in page order.
var (
	askThreadPageQueryAll      = askThreadPageStatement("")
	askThreadPageQueryOpen     = askThreadPageStatement(" and " + asks.NodeStateOf("a") + " = 'open'")
	askThreadPageQueryAnswered = askThreadPageStatement(" and " + asks.NodeStateOf("a") + " = 'answered'")
	askThreadRowsQuery         = `select ` + askReadColumns + ` ` + askReadFrom + `
  join unnest($1::uuid[]) with ordinality picked(thread_id, pos) on a.id = picked.thread_id
  order by picked.pos`
)

// askThreadPageStatement is the ask page statement narrowed by stateFilter, a literal
// condition on the state the ask's node holds or nothing.
func askThreadPageStatement(stateFilter string) string {
	resolution := `(` + asks.NodeResolutionOf("a") + `)`
	return `
 with threads as (
  select a.id, greatest(a.created_at, max(c.created_at),
   regexp_replace(` + asks.NodeAnsweredAtTextOf("a") + `, '(\.\d{6})\d+', '\1')::timestamptz,
   regexp_replace(` + resolution + `->>'at', '(\.\d{6})\d+', '\1')::timestamptz
  ) as last_activity_at, null::text as with_person
  from asks a left join comments c on c.ask_id = a.id
  where a.issue_key = $1` + stateFilter + `
  group by a.id
  having $2 = '' or ` + threadAuthorMatches("a.author") + `
   or bool_or(` + threadAuthorMatches("c.author") + `)
   or user_threads_login(` + asks.NodeAnswererOf("a") + `) = user_threads_login($2)
   or ` + threadAuthorMatches("("+resolution+"->'actor')") + `
 )` + selectThreadPage
}

// selectAskThreads reads the positions of the page the statement of state selects: $1 to $8 are
// threadPage.args, since no ask page has a person.
func (s *server) selectAskThreads(ctx context.Context, key, state string, page threadPage) (selectedThreads, error) {
	var statement string
	switch state {
	case "open":
		statement = askThreadPageQueryOpen
	case "answered":
		statement = askThreadPageQueryAnswered
	default:
		statement = askThreadPageQueryAll
	}
	return selectThreads(ctx, s.deps.Store.Pool, statement, page.args(key)...)
}

// readAskThreadPage selects the asks before loading their details and uses the list's row
// builder, so thread=1 costs one set of batched reads over the page, not a fetch per ask.
func (s *server) readAskThreadPage(ctx context.Context, who model.Actor, key, state string, page threadPage, withThread, trees bool) (askThreadPage, error) {
	selected, err := s.selectAskThreads(ctx, key, state, page)
	if err != nil {
		return askThreadPage{}, err
	}
	result := askThreadPage{Threads: make([]askThreadRow, 0, len(selected.positions)), Before: selected.before, Remaining: selected.remaining}
	if len(selected.positions) == 0 {
		return result, nil
	}
	asks, lastReplies, err := queryAskReads(ctx, s.deps.Store.Pool, who, askThreadRowsQuery, selected.ids())
	if err != nil {
		return askThreadPage{}, err
	}
	reads, err := s.shapeIssueAskRows(ctx, who, asks, lastReplies, withThread, trees)
	if err != nil {
		return askThreadPage{}, err
	}
	for i, read := range reads {
		result.Threads = append(result.Threads, askThreadRow{issueAskRow: read, LastActivityAt: selected.positions[i].activity()})
	}
	return result, nil
}

// shapeIssueAskRows builds the rows shared by listIssueAsks and readAskThreadPage. One tree
// reader serves the asks and any requested threads so their texts can be resolved together.
func (s *server) shapeIssueAskRows(ctx context.Context, who model.Actor, asks []model.Ask, lastReplies map[string]model.AskLastReply, withThread, trees bool) ([]issueAskRow, error) {
	reader := s.readDisplayTrees(ctx, trees)
	rows := make([]issueAskRow, len(asks))
	for i, ask := range asks {
		rows[i].shapedAsk.Ask = ask
		rows[i].shapedAsk.shape(reader)
		if reply, ok := lastReplies[ask.ID]; ok {
			rows[i].LastReply = &reply
		}
	}
	if withThread {
		if err := s.attachIssueAskThreads(ctx, who, rows, reader); err != nil {
			return nil, err
		}
	}
	reader.resolve()
	return rows, nil
}
