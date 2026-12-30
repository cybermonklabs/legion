package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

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
  having $2 = '' or bool_or(` + core.ThreadAuthorMatches("author") + `)
 ), threads as (
  select a.id, a.last_activity_at from activity a join roots r on r.id = a.id
  where $6 = ''
   or ($6 = 'in' and (a.has_person or r.target is null))
   or ($6 = 'none' and not a.has_person and r.target is not null)
 )` + core.SelectThreadPage

func (s *server) readMessageThreadPage(ctx context.Context, who model.Actor, key string, page core.ThreadPage, trees bool) (messageThreadPage, error) {
	answer, _, err := core.PrepareDisplayResponse(ctx, func(ctx context.Context, _ pmdoc.Schema) (messageThreadPage, error) {
		return s.readMessageThreadPageUnder(ctx, who, key, page, trees)
	})
	return answer, err
}

func (s *server) readMessageThreadPageUnder(ctx context.Context, who model.Actor, key string, page core.ThreadPage, trees bool) (messageThreadPage, error) {
	pool := s.Deps.Store.Pool
	selected, err := core.SelectThreads(ctx, pool, messageThreadPageQuery, append(page.Args(key), page.Person, core.LegionDaemonSessionOf(key))...)
	if err != nil {
		return messageThreadPage{}, err
	}
	result := messageThreadPage{Threads: make([]messageThreadRow, 0, len(selected.Positions)), Before: selected.Before, Remaining: selected.Remaining}
	if len(selected.Positions) == 0 {
		return result, nil
	}
	rows, err := pool.Query(ctx, `select `+core.MessageColumns+`
  from unnest($1::uuid[]) with ordinality picked(thread_id, pos)
  join messages on id = picked.thread_id order by picked.pos`, selected.Ids())
	if err != nil {
		return messageThreadPage{}, err
	}
	roots, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Message, error) { return core.ScanMessage(row) })
	if err != nil {
		return messageThreadPage{}, err
	}
	reads, err := s.hydrateMessageThreads(ctx, who, roots, trees)
	if err != nil {
		return messageThreadPage{}, err
	}
	for i, read := range reads {
		result.Threads = append(result.Threads, messageThreadRow{messageRead: read, LastActivityAt: selected.Positions[i].Activity()})
	}
	return result, nil
}

type askThreadRow struct {
	core.IssueAskRow `dispatch:"private"`
	LastActivityAt   string `json:"last_activity_at"`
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
	askThreadRowsQuery         = `select ` + inboxsql.AskReadColumns + `, ` + core.AskReaderScopeColumn(2) + ` ` + askReadFromByKey + `
		where a.id = any($1::uuid[])
		order by array_position($1::uuid[], a.id)`
)

func askThreadPageStatement(stateFilter string) string {
	resolution := `(` + asks.NodeResolutionOf("a") + `)`
	return `
 with threads as (
  select a.id, greatest(a.created_at, max(c.created_at),
   regexp_replace(` + asks.NodeAnsweredAtTextOf("a") + `, '(\.\d{6})\d+', '\1')::timestamptz,
   regexp_replace(` + resolution + `->>'at', '(\.\d{6})\d+', '\1')::timestamptz
  ) as last_activity_at
  from asks a left join comments c on c.ask_id = a.id
  where a.issue_key = $1` + stateFilter + `
  group by a.id
  having $2 = '' or ` + core.ThreadAuthorMatches("a.author") + `
   or bool_or(` + core.ThreadAuthorMatches("c.author") + `)
   or user_threads_login(` + asks.NodeAnswererOf("a") + `) = user_threads_login($2)
   or ` + core.ThreadAuthorMatches("("+resolution+"->'actor')") + `
 )` + core.SelectThreadPage
}

func (s *server) readAskThreadPage(ctx context.Context, who model.Actor, key, state string, page core.ThreadPage, withThread, trees bool) (askThreadPage, error) {
	answer, _, err := core.PrepareDisplayResponse(ctx, func(ctx context.Context, _ pmdoc.Schema) (askThreadPage, error) {
		return s.readAskThreadPageUnder(ctx, who, key, state, page, withThread, trees)
	})
	return answer, err
}

func (s *server) readAskThreadPageUnder(ctx context.Context, who model.Actor, key, state string, page core.ThreadPage, withThread, trees bool) (askThreadPage, error) {
	var statement string
	switch state {
	case "open":
		statement = askThreadPageQueryOpen
	case "answered":
		statement = askThreadPageQueryAnswered
	default:
		statement = askThreadPageQueryAll
	}
	pool := s.Deps.Store.Pool
	selected, err := core.SelectThreads(ctx, pool, statement, page.Args(key)...)
	if err != nil {
		return askThreadPage{}, err
	}
	result := askThreadPage{Threads: make([]askThreadRow, 0, len(selected.Positions)), Before: selected.Before, Remaining: selected.Remaining}
	if len(selected.Positions) == 0 {
		return result, nil
	}
	ids := selected.Ids()
	var stage pgx.Batch
	var asks []model.Ask
	var lastReplies map[string]model.AskLastReply
	core.QueueAskReads(&stage, &asks, &lastReplies, askThreadRowsQuery, ids, refs.VisibilityArg(who))
	var threads *core.ListedAskThreadRows
	if withThread {
		threads = &core.ListedAskThreadRows{IncludeAnswers: true}
	}
	apply := core.QueueAskListDetails(ctx, &stage, who, ids, threads, trees)
	if err := pool.SendBatchInOneTrip(ctx, &stage).Close(); err != nil {
		return askThreadPage{}, err
	}
	if err := apply(core.AskReadPointers(asks)); err != nil {
		return askThreadPage{}, err
	}
	if threads != nil {
		if err := s.CompleteListedAskThreads(ctx, nil, who, ids, threads, trees); err != nil {
			return askThreadPage{}, err
		}
	}
	reads := s.shapeIssueAskRows(ctx, asks, lastReplies, threads, trees)
	for i, read := range reads {
		result.Threads = append(result.Threads, askThreadRow{IssueAskRow: read, LastActivityAt: selected.Positions[i].Activity()})
	}
	return result, nil
}

func (s *server) shapeIssueAskRows(ctx context.Context, asks []model.Ask, lastReplies map[string]model.AskLastReply, threads *core.ListedAskThreadRows, trees bool) []core.IssueAskRow {
	reader := s.ReadDisplayTrees(ctx, trees)
	rows := make([]core.IssueAskRow, len(asks))
	for i, ask := range asks {
		rows[i].ShapedAsk.Ask = ask
		rows[i].ShapedAsk.Shape(reader)
		if reply, ok := lastReplies[ask.ID]; ok {
			rows[i].LastReply = &reply
		}
		if threads != nil {
			thread := threads.Shape(ask.ID, reader)
			rows[i].Thread = &thread
		}
	}
	reader.Resolve()
	return rows
}
