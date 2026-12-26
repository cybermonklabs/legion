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
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const threadActivityTime = "2006-01-02T15:04:05.000000Z"

type threadPage struct {
	limit      int
	before     *threadPosition
	author     string
	person     string
	after      *threadPosition
	offset     int
	withPerson string
}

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

type threadPosition struct {
	at time.Time
	id string
}

func (p threadPosition) activity() string { return p.at.UTC().Format(threadActivityTime) }

func (p threadPosition) cursor() string { return p.activity() + "," + p.id }

func parseThreadPosition(raw string) (threadPosition, bool) {
	at, id, _ := strings.Cut(raw, ",")
	stamp, timeErr := time.Parse(threadActivityTime, at)
	parsed, idErr := uuid.Parse(id)
	position := threadPosition{at: stamp, id: parsed.String()}
	return position, timeErr == nil && idErr == nil && position.cursor() == raw
}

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

var threadPageFixedValues = map[string]string{
	"order":  "activity",
	"limit":  fmt.Sprintf("one integer from 1 to %d", contracts.MaxThreadPageLimit),
	"before": "one position: a UTC timestamp with six fractional digits and Z, a comma, and a lower-case UUID",
	"author": "one non-empty login or session ID",
}

func threadPageValues(key string, people []string) string {
	if key != "person" {
		return threadPageFixedValues[key]
	}
	if len(people) == 0 {
		return "absent (this route does not take a person filter)"
	}
	return "one value: " + strings.Join(people, " or ")
}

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
 ) page on true
 order by page.last_activity_at desc, page.id desc`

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

func (p threadPage) commentArgs(key, artifact string) []any {
	return append(p.args(key), artifact, p.personFilter())
}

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

func threadAuthorMatches(actor string) string {
	return fmt.Sprintf(`(case %[1]s->>'kind'
  when 'user' then user_threads_login(%[1]s->>'id') = user_threads_login($2)
  when 'session' then %[1]s->>'id' = $2
  else false end)`, actor)
}

const commentThreadHasActivity = `
 select exists (
  select 1 from comments root
  where root.issue_key = $1 and root.id = $2 and root.reply_to is null and root.ask_id is null
   and root.created_at <= $3
   and (root.created_at = $3 or exists (
    select 1 from comments reply
    where reply.issue_key = root.issue_key and reply.reply_to = root.id and reply.ask_id is null
     and reply.created_at = $3
   ))
 )`

const messageThreadHasActivity = `
 with recursive entries as (
  select id, created_at from messages
  where issue_key = $1 and id = $2 and in_reply_to is null and created_at <= $3
  union all
  select m.id, m.created_at from entries e join messages m on m.in_reply_to = e.id
 )
 select exists (select 1 from entries where created_at = $3)`

type commentThreadRow struct {
	commentRead
	LastActivityAt string `json:"last_activity_at"`
}

type commentThreadPage struct {
	Threads   []commentThreadRow `json:"threads"`
	Before    *string            `json:"before"`
	Remaining int                `json:"remaining"`
}

const commentPersonTerms = `author->>'kind' = 'user' or (reply_to is null and anchor is not null) or replies_to_quote is not null`

var commentThreadsWith = `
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
 )`

// Historical replies can point to other replies. Walk only the descendants
// of this artifact page's selected roots, without changing unscoped pages.
const scopedCommentThreadRows = `
 with recursive thread_ids as (
  select id from comments where id = any($1::uuid[]) and issue_key = $2 and ask_id is null
  union all
  select c.id from comments c join thread_ids parent on c.reply_to = parent.id
  where c.issue_key = $2 and c.ask_id is null
 )
 select ` + inboxsql.CommentColumns + `
 from comments where id in (select id from thread_ids) order by created_at, id`

var commentThreadPageQuery = commentThreadsWith + selectThreadPage

func (s *server) selectCommentThreads(ctx context.Context, key, artifact string, page threadPage) (selectedThreads, error) {
	return selectThreads(ctx, s.deps.Store.Pool, commentThreadPageQuery, page.commentArgs(key, artifact)...)
}

func (s *server) readCommentThreadPage(ctx context.Context, who model.Actor, key, artifact string, page threadPage, trees bool) (commentThreadPage, error) {
	selected, err := s.selectCommentThreads(ctx, key, artifact, page)
	if err != nil {
		return commentThreadPage{}, err
	}
	threads, err := s.commentThreadRows(ctx, who, key, artifact, selected, trees)
	if err != nil {
		return commentThreadPage{}, err
	}
	return commentThreadPage{Threads: threads, Before: selected.before, Remaining: selected.remaining}, nil
}

func (s *server) commentThreadRows(ctx context.Context, who model.Actor, key, artifact string, selected selectedThreads, trees bool) ([]commentThreadRow, error) {
	pool := s.deps.Store.Pool
	threads := make([]commentThreadRow, len(selected.positions))
	if len(threads) == 0 {
		return threads, nil
	}
	statement := `select ` + inboxsql.CommentColumns + `
  from comments where (id = any($1::uuid[]) or reply_to = any($1::uuid[]))
   and issue_key = $2 and ask_id is null
  order by created_at, id`
	if artifact != "" {
		statement = scopedCommentThreadRows
	}
	rows, err := pool.Query(ctx, statement, selected.ids(), key)
	if err != nil {
		return nil, err
	}
	comments, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Comment, error) { return scanComment(row) })
	if err != nil {
		return nil, err
	}
	comments, err = s.hydrateCommentReads(ctx, pool, everyReader, who, comments)
	if err != nil {
		return nil, err
	}
	indexes := make(map[string]int, len(selected.positions))
	for i, pos := range selected.positions {
		indexes[pos.id] = i
		threads[i] = commentThreadRow{commentRead: commentRead{Replies: []shapedComment{}}, LastActivityAt: pos.activity()}
	}
	parents := make(map[string]string)
	if artifact != "" {
		for _, comment := range comments {
			if comment.ReplyTo != nil {
				parents[comment.ID] = *comment.ReplyTo
			}
		}
	}
	reader := s.readDisplayTrees(ctx, trees)
	reads := shapedComments(comments, reader)
	reader.resolve()
	for _, read := range reads {
		if read.ReplyTo == nil {
			threads[indexes[read.ID]].Comment = read
		} else {
			index, ok := indexes[*read.ReplyTo]
			if !ok {
				ancestor := *read.ReplyTo
				for ancestor != "" && !ok {
					ancestor = parents[ancestor]
					index, ok = indexes[ancestor]
				}
				if !ok {
					continue
				}
			}
			indexes[read.ID] = index
			thread := &threads[index]
			thread.Replies = append(thread.Replies, read)
		}
	}
	return threads, nil
}

type messageThreadRow struct {
	messageRead
	LastActivityAt string `json:"last_activity_at"`
}

type messageThreadPage struct {
	Threads   []messageThreadRow `json:"threads"`
	Before    *string            `json:"before"`
	Remaining int                `json:"remaining"`
}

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

func (s *server) selectMessageThreads(ctx context.Context, key string, page threadPage) (selectedThreads, error) {
	return selectThreads(ctx, s.deps.Store.Pool, messageThreadPageQuery, append(page.args(key), page.personFilter(), legionDaemonSessionOf(key))...)
}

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

func (s *server) messageThreadRows(ctx context.Context, who model.Actor, selected selectedThreads, trees bool) ([]messageThreadRow, error) {
	threads := make([]messageThreadRow, 0, len(selected.positions))
	if len(selected.positions) == 0 {
		return threads, nil
	}
	pool := s.deps.Store.Pool
	rows, err := pool.Query(ctx, `select `+messageColumns+`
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

type askThreadRow struct {
	issueAskRow
	LastActivityAt string `json:"last_activity_at"`
}

type askThreadPage struct {
	Threads   []askThreadRow `json:"threads"`
	Before    *string        `json:"before"`
	Remaining int            `json:"remaining"`
}

var (
	askThreadPageQueryAll      = askThreadPageStatement("")
	askThreadPageQueryOpen     = askThreadPageStatement(" and " + asks.NodeStateOf("a") + " = 'open'")
	askThreadPageQueryAnswered = askThreadPageStatement(" and " + asks.NodeStateOf("a") + " = 'answered'")
	askThreadRowsQuery         = `select ` + inboxsql.AskReadColumns + `, ` + askReaderScopeColumn(2) + ` ` + inboxsql.AskReadFrom + `
  join unnest($1::uuid[]) with ordinality picked(thread_id, pos) on a.id = picked.thread_id
  order by picked.pos`
)

func askActivityTimestamp(text string) string {
	return `regexp_replace(` + text + `, '(\.\d{6})\d+', '\1')::timestamptz`
}

var askThreadHasActivity = `
 select exists (
  select 1 from asks a
  where a.issue_key = $1 and a.id = $2 and a.created_at <= $3
   and ($3 in (a.created_at, ` + askActivityTimestamp(asks.NodeAnsweredAtTextOf("a")) + `,
     ` + askActivityTimestamp(`(`+asks.NodeResolutionOf("a")+`)->>'at'`) + `)
    or exists (select 1 from comments c where c.ask_id = a.id and c.created_at = $3)
    or exists (
     select 1 from events e
     where e.issue_key = a.issue_key and e.payload->>'id' = a.id::text
      and e.type in ('ask.answered', 'ask.resolved')
      and $3 = ` + askActivityTimestamp(`case e.type when 'ask.answered' then e.payload->'answer'->>'at'
       else e.payload->'resolution'->>'at' end`) + `
    ))
 )`

func askThreadPageStatement(stateFilter string) string {
	resolution := `(` + asks.NodeResolutionOf("a") + `)`
	return `
 with threads as (
  select a.id, greatest(a.created_at, max(c.created_at),
   ` + askActivityTimestamp(asks.NodeAnsweredAtTextOf("a")) + `,
   ` + askActivityTimestamp(resolution+`->>'at'`) + `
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
	pool := s.deps.Store.Pool
	return selectThreads(ctx, pool, statement, page.args(key)...)
}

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
