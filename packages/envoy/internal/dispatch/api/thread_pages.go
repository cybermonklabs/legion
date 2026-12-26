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
	limit        int
	before       *threadPosition
	author       string
	person       string
	conversation bool
}

type threadPosition struct {
	at time.Time
	id string
}

func (p threadPosition) activity(conversation bool) string {
	if conversation {
		return p.at.UTC().Format(time.RFC3339Nano)
	}
	return p.at.UTC().Format(threadActivityTime)
}

func (p threadPosition) cursor(conversation bool) string {
	return p.activity(conversation) + "," + p.id
}

func parseThreadPage(query url.Values, allowConversation bool, people ...string) (*threadPage, error) {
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
	conversation := allowConversation && query.Get("order") == "conversation"
	if query.Get("order") != "activity" && !conversation {
		return nil, invalid("order")
	}
	p := &threadPage{limit: contracts.DefaultThreadPageLimit, author: query.Get("author"), person: query.Get("person"), conversation: conversation}
	if limit, present, valid := parseQueryInt(query, "limit", 1, contracts.MaxThreadPageLimit); present {
		if !valid {
			return nil, invalid("limit")
		}
		p.limit = limit
	}
	if query.Has("before") {
		before := query.Get("before")
		at, id, _ := strings.Cut(before, ",")
		layout := threadActivityTime
		if conversation {
			layout = time.RFC3339Nano
		}
		stamp, timeErr := time.Parse(layout, at)
		parsed, idErr := uuid.Parse(id)
		pos := threadPosition{at: stamp, id: parsed.String()}
		if timeErr != nil || idErr != nil || pos.cursor(conversation) != before {
			if conversation {
				return nil, errorf(apicode.InvalidQuery, "before must be a UTC RFC 3339 timestamp at full precision, a comma, and a lower-case UUID")
			}
			return nil, invalid("before")
		}
		p.before = &pos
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
 select id::text, last_activity_at, count(*) over ()
 from threads
 where $3::timestamptz is null or (last_activity_at, id) < ($3, $4::uuid)
 order by last_activity_at desc, id desc
 limit $5`

func (p threadPage) args(key string) []any {
	var at, id any
	if p.before != nil {
		at, id = p.before.at, p.before.id
		if p.conversation {
			at = p.before.activity(true)
		}
	}
	return []any{key, p.author, at, id, p.limit}
}

func (p threadPage) commentArgs(key, artifact string) []any {
	return append(p.args(key), artifact, p.person)
}

type selectedThreads struct {
	positions []threadPosition
	before    *string
	remaining int
}

func (s selectedThreads) ids() []string {
	ids := make([]string, len(s.positions))
	for i, pos := range s.positions {
		ids[i] = pos.id
	}
	return ids
}

func selectThreads(ctx context.Context, q queryer, statement string, conversation bool, args ...any) (selectedThreads, error) {
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return selectedThreads{}, err
	}
	defer rows.Close()
	var result selectedThreads
	var total int
	for rows.Next() {
		var pos threadPosition
		if conversation {
			var seconds int64
			var nanos int64
			if err := rows.Scan(&pos.id, &seconds, &nanos, &total); err != nil {
				return selectedThreads{}, err
			}
			pos.at = time.Unix(seconds, nanos)
		} else if err := rows.Scan(&pos.id, &pos.at, &total); err != nil {
			return selectedThreads{}, err
		}
		result.positions = append(result.positions, pos)
	}
	if err := rows.Err(); err != nil {
		return selectedThreads{}, err
	}
	result.remaining = total - len(result.positions)
	if result.remaining > 0 {
		result.before = new(result.positions[len(result.positions)-1].cursor(conversation))
	}
	return result, nil
}

func threadAuthorMatches(actor string) string {
	return fmt.Sprintf(`(case %[1]s->>'kind'
  when 'user' then user_threads_login(%[1]s->>'id') = user_threads_login($2)
  when 'session' then %[1]s->>'id' = $2
  else false end)`, actor)
}

type commentThreadRow struct {
	commentRead
	LastActivityAt string `json:"last_activity_at"`
}

type commentThreadPage struct {
	Threads   []commentThreadRow `json:"threads"`
	Before    *string            `json:"before"`
	Remaining int                `json:"remaining"`
}

var commentThreadsWith = `
 with threads as (
  select coalesce(reply_to, id) as id, max(created_at) as last_activity_at
  from comments
  where issue_key = $1 and ask_id is null
  group by coalesce(reply_to, id)
  having bool_or(reply_to is null)
   and ($2 = '' or bool_or(` + threadAuthorMatches("author") + `))
   and ($6 = '' or bool_or(reply_to is null and anchor->>'artifact_id' = $6))
   and ($7 = '' or bool_or(author->>'kind' = 'user' or
    (reply_to is null and anchor is not null) or replies_to_quote is not null))
 )`

var conversationCommentThreadQuery = commentThreadsWith + selectConversationThreadPage(`extract(epoch from last_activity_at)`)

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

func (s *server) readCommentThreadPage(ctx context.Context, who model.Actor, key, artifact string, page threadPage, trees bool) (commentThreadPage, error) {
	pool := s.deps.Store.Pool
	statement := commentThreadPageQuery
	if page.conversation {
		statement = conversationCommentThreadQuery
	}
	selected, err := selectThreads(ctx, pool, statement, page.conversation, page.commentArgs(key, artifact)...)
	if err != nil {
		return commentThreadPage{}, err
	}
	result := commentThreadPage{Threads: make([]commentThreadRow, len(selected.positions)), Before: selected.before, Remaining: selected.remaining}
	if len(selected.positions) == 0 {
		return result, nil
	}
	statement = `select ` + inboxsql.CommentColumns + `
  from comments where (id = any($1::uuid[]) or reply_to = any($1::uuid[]))
   and issue_key = $2 and ask_id is null
  order by created_at, id`
	if artifact != "" {
		statement = scopedCommentThreadRows
	}
	rows, err := pool.Query(ctx, statement, selected.ids(), key)
	if err != nil {
		return commentThreadPage{}, err
	}
	comments, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Comment, error) { return scanComment(row) })
	if err != nil {
		return commentThreadPage{}, err
	}
	comments, err = s.hydrateCommentReads(ctx, pool, everyReader, who, comments)
	if err != nil {
		return commentThreadPage{}, err
	}
	indexes := make(map[string]int, len(selected.positions))
	for i, pos := range selected.positions {
		indexes[pos.id] = i
		result.Threads[i] = commentThreadRow{commentRead: commentRead{Replies: []shapedComment{}}, LastActivityAt: pos.activity(page.conversation)}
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
			result.Threads[indexes[read.ID]].Comment = read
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
			thread := &result.Threads[index]
			thread.Replies = append(thread.Replies, read)
		}
	}
	return result, nil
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
  select id, author, created_at, target
  from messages
  where issue_key = $1 and in_reply_to is null
   and ($6 = '' or not (author->>'kind' = 'session' and author->>'id' = $7))
 ), entries as (
  select id as root_id, id, author, created_at from roots
  union all
  select e.root_id, m.id, m.author, m.created_at
  from entries e join messages m on m.in_reply_to = e.id
 ), activity as (
  select root_id as id, max(created_at) as last_activity_at, bool_or(author->>'kind' = 'user') as has_person
  from entries group by root_id
  having $2 = '' or bool_or(` + threadAuthorMatches("author") + `)
 ), threads as (
  select a.id, a.last_activity_at from activity a join roots r on r.id = a.id
  where $6 = ''
   or ($6 = 'in' and (a.has_person or r.target is null))
   or ($6 = 'none' and not a.has_person and r.target is not null)
 )` + selectThreadPage

func (s *server) readMessageThreadPage(ctx context.Context, who model.Actor, key string, page threadPage, trees bool) (messageThreadPage, error) {
	pool := s.deps.Store.Pool
	selected, err := selectThreads(ctx, pool, messageThreadPageQuery, false, append(page.args(key), page.person, legionDaemonSessionOf(key))...)
	if err != nil {
		return messageThreadPage{}, err
	}
	result := messageThreadPage{Threads: make([]messageThreadRow, 0, len(selected.positions)), Before: selected.before, Remaining: selected.remaining}
	if len(selected.positions) == 0 {
		return result, nil
	}
	rows, err := pool.Query(ctx, `select `+messageColumns+`
  from unnest($1::uuid[]) with ordinality picked(thread_id, pos)
  join messages on id = picked.thread_id order by picked.pos`, selected.ids())
	if err != nil {
		return messageThreadPage{}, err
	}
	roots, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Message, error) { return scanMessage(row) })
	if err != nil {
		return messageThreadPage{}, err
	}
	reads, err := s.hydrateMessageThreads(ctx, who, roots, trees)
	if err != nil {
		return messageThreadPage{}, err
	}
	for i, read := range reads {
		result.Threads = append(result.Threads, messageThreadRow{messageRead: read, LastActivityAt: selected.positions[i].activity(false)})
	}
	return result, nil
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
	askThreadPageQueryAll            = askThreadPageStatement("", false)
	askThreadPageQueryOpen           = askThreadPageStatement(" and "+asks.NodeStateOf("a")+" = 'open'", false)
	askThreadPageQueryAnswered       = askThreadPageStatement(" and "+asks.NodeStateOf("a")+" = 'answered'", false)
	conversationAskPageQueryAll      = askThreadPageStatement("", true)
	conversationAskPageQueryOpen     = askThreadPageStatement(" and "+asks.NodeStateOf("a")+" = 'open'", true)
	conversationAskPageQueryAnswered = askThreadPageStatement(" and "+asks.NodeStateOf("a")+" = 'answered'", true)
	askThreadRowsQuery               = `select ` + inboxsql.AskReadColumns + `, ` + askReaderScopeColumn(2) + ` ` + inboxsql.AskReadFrom + `
  join unnest($1::uuid[]) with ordinality picked(thread_id, pos) on a.id = picked.thread_id
  order by picked.pos`
)

func askThreadPageStatement(stateFilter string, conversation bool) string {
	resolution := `(` + asks.NodeResolutionOf("a") + `)`
	answered := asks.NodeAnsweredAtTextOf("a")
	resolved := resolution + `->>'at'`
	activity := `greatest(a.created_at, max(c.created_at),
   regexp_replace(` + answered + `, '(\.\d{6})\d+', '\1')::timestamptz,
   regexp_replace(` + resolved + `, '(\.\d{6})\d+', '\1')::timestamptz)`
	selection := selectThreadPage
	if conversation {
		activity = `greatest(extract(epoch from a.created_at), extract(epoch from max(c.created_at)), ` +
			preciseThreadActivity(answered) + `, ` + preciseThreadActivity(resolved) + `)`
		selection = selectConversationThreadPage("last_activity_at")
	}
	return `
 with threads as (
  select a.id, ` + activity + ` as last_activity_at
  from asks a left join comments c on c.ask_id = a.id
  where a.issue_key = $1` + stateFilter + `
  group by a.id
  having $2 = '' or ` + threadAuthorMatches("a.author") + `
   or bool_or(` + threadAuthorMatches("c.author") + `)
   or user_threads_login(` + asks.NodeAnswererOf("a") + `) = user_threads_login($2)
   or ` + threadAuthorMatches("("+resolution+"->'actor')") + `
 )` + selection
}

func (s *server) readAskThreadPage(ctx context.Context, who model.Actor, key, state string, page threadPage, withThread, trees bool) (askThreadPage, error) {
	var statement string
	switch state {
	case "open":
		statement = askThreadPageQueryOpen
	case "answered":
		statement = askThreadPageQueryAnswered
	default:
		statement = askThreadPageQueryAll
	}
	if page.conversation {
		switch state {
		case "open":
			statement = conversationAskPageQueryOpen
		case "answered":
			statement = conversationAskPageQueryAnswered
		default:
			statement = conversationAskPageQueryAll
		}
	}
	pool := s.deps.Store.Pool
	selected, err := selectThreads(ctx, pool, statement, page.conversation, page.args(key)...)
	if err != nil {
		return askThreadPage{}, err
	}
	result := askThreadPage{Threads: make([]askThreadRow, 0, len(selected.positions)), Before: selected.before, Remaining: selected.remaining}
	if len(selected.positions) == 0 {
		return result, nil
	}
	asks, lastReplies, err := queryAskReads(ctx, pool, who, askThreadRowsQuery, selected.ids())
	if err != nil {
		return askThreadPage{}, err
	}
	reads, err := s.shapeIssueAskRows(ctx, who, asks, lastReplies, withThread, trees)
	if err != nil {
		return askThreadPage{}, err
	}
	for i, read := range reads {
		result.Threads = append(result.Threads, askThreadRow{issueAskRow: read, LastActivityAt: selected.positions[i].activity(page.conversation)})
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
